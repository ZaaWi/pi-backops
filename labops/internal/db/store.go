// store.go — runtime configuration store for LabOps.
//
// Mirrors the goproxy layered design applied to the gateway runtime store:
//
//	load chain:  Redis (hot)  ->  Postgres (durable)  ->  schema defaults
//
// The store holds one document per catalog scope in gateway_config (appdb).
// The hot layer is scoped to the backops Redis account.
// Every change is appended to `audit_log` in the same Postgres transaction
// (policy §7/§9: audited, append-only), then flushed to Redis.
package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"

	"labops/internal/audit"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

var (
	errScopeMissing = errors.New("configuration scope not found")
)

const (
	SourceRedis    = "redis"
	SourcePostgres = "postgres"
	SourceDefault  = "defaults"
)

// RuntimeStore keeps the control plane testable without database connections.
// The production store retains its existing Redis/Postgres transaction path.
type RuntimeStore interface {
	Load(context.Context, string) ([]byte, int64, string, error)
	SaveWithAudit(context.Context, string, []byte, int64, string, string, []audit.Entry) error
	AuditOnly(context.Context, string, string, string, []audit.Entry) error
	RecentAudit(context.Context, audit.Filter) ([]audit.Row, error)
}

func (s *Store) redisKey(scope string) string {
	if scope == "watchdog_state" {
		return "backops:watchdog:state"
	}
	return "backops:gateway:config:" + scope
}

// load returns the raw payload and version for a scope following
// Redis -> Postgres -> (nil, SourceDefault). A missing row is not an error.
func (s *Store) Load(ctx context.Context, scope string) ([]byte, int64, string, error) {
	payload, version, err := s.loadRedis(ctx, scope)
	if err == nil {
		s.setSource(SourceRedis)
		return payload, version, SourceRedis, nil
	}

	cacheErr := err
	payload, version, err = s.loadPostgres(ctx, scope)
	if err == nil {
		s.setSource(SourcePostgres)
		return payload, version, SourcePostgres, nil
	}

	// Never overwrite a saved alarm policy with defaults after a failed read.
	if !errors.Is(err, errScopeMissing) {
		return nil, 0, SourceDefault, err
	}
	if !errors.Is(cacheErr, errScopeMissing) {
		return nil, 0, "", cacheErr
	}
	s.setSource(SourceDefault)
	return nil, 0, SourceDefault, nil
}

func (s *Store) loadRedis(ctx context.Context, scope string) ([]byte, int64, error) {
	raw, err := s.Redis.Get(ctx, s.redisKey(scope)).Result()
	if errors.Is(err, redis.Nil) {
		return nil, 0, errScopeMissing
	}
	if err != nil {
		return nil, 0, fmt.Errorf("redis get: %w", err)
	}
	var doc struct {
		Version int64           `json:"version"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, 0, fmt.Errorf("redis payload json: %w", err)
	}
	if len(doc.Payload) == 0 || doc.Version < 0 {
		return nil, 0, errors.New("invalid cache document")
	}
	return doc.Payload, doc.Version, nil
}

func (s *Store) loadPostgres(ctx context.Context, scope string) ([]byte, int64, error) {
	conn, err := s.Acquire(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Release()

	return readConfig(conn.QueryRow(ctx, selectConfig, scope))
}

const selectConfig = `SELECT payload::text, version FROM gateway_config WHERE scope = $1`

func readConfig(row pgx.Row) ([]byte, int64, error) {
	var payload []byte
	var version int64
	err := row.Scan(&payload, &version)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, errScopeMissing
		}
		return nil, 0, fmt.Errorf("pg select: %w", err)
	}
	return payload, version, nil
}

// LoadDurable reads the authoritative document directly from PostgreSQL.
// An absent scope returns a nil payload.
func (s *Store) LoadDurable(ctx context.Context, scope string) ([]byte, int64, error) {
	payload, version, err := s.loadPostgres(ctx, scope)
	if errors.Is(err, errScopeMissing) {
		err = nil
	}
	return payload, version, err
}

type ConfigChange struct {
	Payload       []byte
	Version       int64
	Actor, Reason string
	Entries       []audit.Entry
}

// UpdateDurable serializes read/apply/save operations on a PostgreSQL-only
// scope, including its first save. A nil change releases the lock without
// writing a document or audit entries.
func (s *Store) UpdateDurable(ctx context.Context, scope string, apply func(context.Context, []byte, int64) (*ConfigChange, error)) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "labops:gateway_config:"+scope); err != nil {
		return err
	}
	payload, version, err := readConfig(tx.QueryRow(ctx, selectConfig, scope))
	if err != nil && !errors.Is(err, errScopeMissing) {
		return err
	}
	change, err := apply(ctx, payload, version)
	if err != nil || change == nil {
		return err
	}
	if err := writeConfig(ctx, tx, scope, *change); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// saveWithAudit durably records a scope document change and its audit trail
// in one transaction, then flushes the hot Redis copy. A failure before the
// commit leaves nothing applied; a Redis failure is logged but does not lose
// the durable change (the boot chain heals on the next load).
func (s *Store) SaveWithAudit(ctx context.Context, scope string, payload []byte, version int64, actor, reason string, entries []audit.Entry) error {
	conn, err := s.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pg begin: %w", err)
	}
	defer tx.Rollback(ctx)

	change := ConfigChange{Payload: payload, Version: version, Actor: actor, Reason: reason, Entries: entries}
	if err := writeConfig(ctx, tx, scope, change); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pg commit: %w", err)
	}

	if err := s.saveRedis(ctx, scope, payload, version); err != nil {
		log.Printf("store[redis %s] hot copy not updated (durable commit succeeded)", scope)
	}
	s.setSource(SourceRedis)
	return nil
}

func writeConfig(ctx context.Context, tx pgx.Tx, scope string, change ConfigChange) error {
	query := `INSERT INTO gateway_config (scope, payload, version, updated_at)
	 VALUES ($1, $2::jsonb, $3, now())
	 ON CONFLICT (scope) DO UPDATE SET payload = EXCLUDED.payload,
	                                       version = EXCLUDED.version,
	                                       updated_at = now()`
	if _, err := tx.Exec(ctx, query, scope, string(change.Payload), change.Version); err != nil {
		return fmt.Errorf("pg write gateway_config: %w", err)
	}
	return audit.Append(ctx, tx, change.Actor, scope, change.Reason, change.Entries)
}

func (s *Store) saveRedis(ctx context.Context, scope string, payload []byte, version int64) error {
	raw, _ := json.Marshal(map[string]any{"version": version, "payload": json.RawMessage(payload)})
	return s.Redis.Set(ctx, s.redisKey(scope), string(raw), 0).Err()
}

// auditOnly appends audit rows without touching gateway_config — used by
// Secret-key rotations, which live only in Kubernetes Secrets (§5).
func (s *Store) AuditOnly(ctx context.Context, actor, scope, reason string, entries []audit.Entry) error {
	conn, err := s.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pg begin: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := audit.Append(ctx, tx, actor, scope, reason, entries); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recentAudit returns the newest audit rows (policy §7: last 50 in the UI).
func (s *Store) RecentAudit(ctx context.Context, f audit.Filter) ([]audit.Row, error) {
	conn, err := s.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	return audit.List(ctx, conn, f)
}

func (s *Store) setSource(src string) {
	s.mu.Lock()
	s.lastSource = src
	s.mu.Unlock()
}

type Store struct {
	Pool       *pgxpool.Pool
	Redis      *redis.Client
	mu         sync.Mutex
	lastSource string
}

func (s *Store) Acquire(ctx context.Context) (*pgxpool.Conn, error) { return s.Pool.Acquire(ctx) }
