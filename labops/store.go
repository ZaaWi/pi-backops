// store.go — runtime configuration store for LabOps.
//
// Mirrors the goproxy layered design applied to the gateway runtime store:
//
//	load chain:  Redis (hot)  ->  Postgres (durable)  ->  schema defaults
//
// The store holds one document per catalog scope in `gateway_config` (appdb)
// with the same `pi-mix:gateway:config:<scope>` Redis key used by goproxy, so
// the hot layer is shared and respects the existing `pi-mix` Redis ACL.
// Every change is appended to `audit_log` in the same Postgres transaction
// (policy §7/§9: audited, append-only), then flushed to Redis.
//
// Newly-scheduled pods experience a short post-start NetworkPolicy admission
// lag (kube-router ipset refresh, ~5-15s). All Postgres work retries through
// that window so first-boot store access is not a bootstrap dependency.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

var (
	errScopeMissing         = errors.New("configuration scope not found")
	errStoreVersionConflict = errors.New("configuration version conflict")
)

const (
	sourceRedis    = "redis"
	sourcePostgres = "postgres"
	sourceDefault  = "defaults"
)

// auditEntry is one changed field within a change. `before`/`after` are raw
// payload fragments; secrets are represented by their checksums upstream.
type auditEntry struct {
	Field  string          `json:"field"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

// auditRow is a materialized audit_log row for the UI's recent-changes panel.
type auditRow struct {
	ID     int64           `json:"id"`
	TS     time.Time       `json:"ts"`
	Actor  string          `json:"actor"`
	Scope  string          `json:"scope"`
	Field  string          `json:"field"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
	Reason string          `json:"reason"`
}

// runtimeStore keeps the control plane testable without database connections.
// The production store retains its existing Redis/Postgres transaction path.
type runtimeStore interface {
	load(context.Context, string) ([]byte, int64, string, error)
	saveWithAudit(context.Context, string, []byte, int64, string, string, []auditEntry) error
	auditOnly(context.Context, string, string, string, []auditEntry) error
	recentAudit(context.Context, int) ([]auditRow, error)
}

type store struct {
	rdb *redis.Client
	dsn string

	pgAttempts int
	pgRetryMs  int

	mu         sync.Mutex // guards lastSource
	lastSource string
}

func newStore() *store {
	addr := env("REDIS_ADDR", "redis.database.svc.cluster.local:6379")
	return &store{
		rdb: redis.NewClient(&redis.Options{
			Addr:         addr,
			Username:     env("REDIS_USERNAME", "pi-mix"),
			Password:     env("REDIS_PASSWORD", ""),
			DialTimeout:  3 * time.Second,
			ReadTimeout:  3 * time.Second,
			WriteTimeout: 3 * time.Second,
		}),
		dsn:        pgDSN(),
		pgAttempts: 6,
		pgRetryMs:  2000,
		lastSource: sourceDefault,
	}
}

func pgDSN() string {
	host := env("PG_HOST", "postgres.database.svc.cluster.local")
	port := env("PG_PORT", "5432")
	user := env("PG_USER", "gateway")
	pass := env("PG_PASSWORD", "")
	db := env("PG_DB", "appdb")
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, pass, host, port, db)
}

func (s *store) redisKey(scope string) string {
	if scope == cudyCyclesScope {
		return cudyCyclesKey
	}
	if scope == "watchdog_state" {
		return "pi-mix:watchdog:state"
	}
	return "pi-mix:gateway:config:" + scope
}

// connect establishes a Postgres connection, retrying through the short
// NetworkPolicy admission lag any newly-scheduled pod hits on first contact.
func (s *store) connect(ctx context.Context) (*pgx.Conn, error) {
	var lastErr error
	for attempt := 0; attempt < s.pgAttempts; attempt++ {
		conn, err := pgx.Connect(ctx, s.dsn)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if attempt+1 < s.pgAttempts {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(s.pgRetryMs) * time.Millisecond):
			}
		}
	}
	return nil, fmt.Errorf("pg connect after %d attempts: %w", s.pgAttempts, lastErr)
}

// load returns the raw payload and version for a scope following
// Redis -> Postgres -> (nil, sourceDefault). A missing row is not an error.
func (s *store) load(ctx context.Context, scope string) ([]byte, int64, string, error) {
	// The ledger supplies billing boundaries, so reads use the durable row.
	if scope == cudyCyclesScope {
		payload, version, err := s.loadPostgres(ctx, scope)
		if errors.Is(err, errScopeMissing) {
			return nil, 0, sourceDefault, nil
		}
		return payload, version, sourcePostgres, err
	}
	payload, version, err := s.loadRedis(ctx, scope)
	if err == nil {
		s.setSource(sourceRedis)
		return payload, version, sourceRedis, nil
	}
	log.Printf("store[redis %s]: %v", scope, err)

	payload, version, err = s.loadPostgres(ctx, scope)
	if err == nil {
		s.setSource(sourcePostgres)
		return payload, version, sourcePostgres, nil
	}
	log.Printf("store[postgres %s]: %v", scope, err)
	// Never overwrite a saved alarm policy with defaults after a failed read.
	if (scope == "watchdog" || scope == "watchdog_state") && !errors.Is(err, errScopeMissing) {
		return nil, 0, sourceDefault, err
	}
	s.setSource(sourceDefault)
	return nil, 0, sourceDefault, nil
}

func (s *store) loadRedis(ctx context.Context, scope string) ([]byte, int64, error) {
	raw, err := s.rdb.Get(ctx, s.redisKey(scope)).Result()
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
	return doc.Payload, doc.Version, nil
}

func (s *store) loadPostgres(ctx context.Context, scope string) ([]byte, int64, error) {
	conn, err := s.connect(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close(ctx)

	var payload []byte
	var version int64
	err = conn.QueryRow(ctx,
		`SELECT payload::text, version FROM gateway_config WHERE scope = $1`,
		scope).Scan(&payload, &version)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, errScopeMissing
		}
		return nil, 0, fmt.Errorf("pg select: %w", err)
	}
	return payload, version, nil
}

// saveWithAudit durably records a scope document change and its audit trail
// in one transaction, then flushes the hot Redis copy. A failure before the
// commit leaves nothing applied; a Redis failure is logged but does not lose
// the durable change (the boot chain heals on the next load).
func (s *store) saveWithAudit(ctx context.Context, scope string, payload []byte, version int64, actor, reason string, entries []auditEntry) error {
	conn, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pg begin: %w", err)
	}
	defer tx.Rollback(ctx)

	query := `INSERT INTO gateway_config (scope, payload, version, updated_at)
	 VALUES ($1, $2::jsonb, $3, now())
	 ON CONFLICT (scope) DO UPDATE SET payload = EXCLUDED.payload,
	                                       version = EXCLUDED.version,
	                                       updated_at = now()`
	if scope == cudyCyclesScope {
		if version == 1 {
			query = `INSERT INTO gateway_config (scope, payload, version, updated_at)
			 VALUES ($1, $2::jsonb, $3, now()) ON CONFLICT (scope) DO NOTHING`
		} else {
			query = `UPDATE gateway_config SET payload = $2::jsonb, version = $3, updated_at = now()
			 WHERE scope = $1 AND version = $3::bigint - 1`
		}
	}
	result, err := tx.Exec(ctx, query, scope, string(payload), version)
	if err != nil {
		return fmt.Errorf("pg write gateway_config: %w", err)
	}
	if result.RowsAffected() == 0 {
		return errStoreVersionConflict
	}
	for _, e := range entries {
		if _, err := tx.Exec(ctx,
			`INSERT INTO audit_log (actor, scope, field, before_val, after_val, reason)
			 VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6)`,
			actor, scope, e.Field, jsonOrNull(e.Before), jsonOrNull(e.After), reason); err != nil {
			return fmt.Errorf("pg insert audit_log: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pg commit: %w", err)
	}

	if scope == cudyCyclesScope {
		mirrorCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.syncCudyCycleMirrorOnConn(mirrorCtx, conn); err != nil {
			log.Printf("store[redis %s] hot copy not updated (durable commit succeeded): %v", scope, err)
		}
		return nil
	}
	if err := s.saveRedis(ctx, scope, payload, version); err != nil {
		log.Printf("store[redis %s] hot copy not updated (durable commit succeeded): %v", scope, err)
	}
	s.setSource(sourceRedis)
	return nil
}

func (s *store) saveRedis(ctx context.Context, scope string, payload []byte, version int64) error {
	raw, _ := json.Marshal(map[string]any{"version": version, "payload": json.RawMessage(payload)})
	return s.rdb.Set(ctx, s.redisKey(scope), string(raw), 0).Err()
}

func (s *store) syncCudyCycleMirror(ctx context.Context) error {
	conn, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return s.syncCudyCycleMirrorOnConn(ctx, conn)
}

func (s *store) syncCudyCycleMirrorOnConn(ctx context.Context, conn *pgx.Conn) error {
	// Hold the row lock while mirroring the latest committed version so a
	// delayed startup sync or writer cannot overwrite a newer Redis copy.
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var payload []byte
	var version int64
	if err := tx.QueryRow(ctx, `SELECT payload::text, version FROM gateway_config
	 WHERE scope = $1 FOR UPDATE`, cudyCyclesScope).Scan(&payload, &version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	raw, err := json.Marshal(struct {
		Version int64           `json:"version"`
		Payload json.RawMessage `json:"payload"`
	}{version, payload})
	if err != nil {
		return err
	}
	return s.rdb.Set(ctx, cudyCyclesKey, string(raw), 0).Err()
}

// auditOnly appends audit rows without touching gateway_config — used by
// Secret-key rotations, which live only in Kubernetes Secrets (§5).
func (s *store) auditOnly(ctx context.Context, actor, scope, reason string, entries []auditEntry) error {
	conn, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pg begin: %w", err)
	}
	defer tx.Rollback(ctx)

	for _, e := range entries {
		if _, err := tx.Exec(ctx,
			`INSERT INTO audit_log (actor, scope, field, before_val, after_val, reason)
			 VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6)`,
			actor, scope, e.Field, jsonOrNull(e.Before), jsonOrNull(e.After), reason); err != nil {
			return fmt.Errorf("pg insert audit_log: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// recentAudit returns the newest audit rows (policy §7: last 50 in the UI).
func (s *store) recentAudit(ctx context.Context, limit int) ([]auditRow, error) {
	if limit <= 0 {
		limit = 50
	}
	conn, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)

	rows, err := conn.Query(ctx,
		`SELECT id, ts, actor, scope, field,
		        COALESCE(before_val::text, 'null'), COALESCE(after_val::text, 'null'), reason
		 FROM audit_log ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("pg audit select: %w", err)
	}
	defer rows.Close()

	var out []auditRow
	for rows.Next() {
		var r auditRow
		var before, after string
		if err := rows.Scan(&r.ID, &r.TS, &r.Actor, &r.Scope, &r.Field, &before, &after, &r.Reason); err != nil {
			return nil, fmt.Errorf("pg audit scan: %w", err)
		}
		r.Before = json.RawMessage(defaultNull(before))
		r.After = json.RawMessage(defaultNull(after))
		out = append(out, r)
	}
	return out, rows.Err()
}

func jsonOrNull(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return string(raw)
}

// defaultNull guarantees a valid JSON literal for empty SQL text columns so
// json.RawMessage never holds zero-length bytes (which the encoding layer
// rejects as unexpected end of JSON input).
func defaultNull(value string) string {
	if value == "" {
		return "null"
	}
	return value
}

func (s *store) setSource(src string) {
	s.mu.Lock()
	s.lastSource = src
	s.mu.Unlock()
}

// isUndefinedTable matches Postgres SQLSTATE 42P01, e.g. before the
// gateway_config migration has been applied.
func isUndefinedTable(err error) bool {
	var pgErr interface{ Code() string }
	if errors.As(err, &pgErr) {
		return pgErr.Code() == "42P01"
	}
	return false
}
