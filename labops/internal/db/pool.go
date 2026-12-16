package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	waitReadyAttempts = 10
	waitReadyTimeout  = 3 * time.Second
	waitReadyBackoff  = 2 * time.Second
)

type pinger interface {
	Ping(context.Context) error
}

//go:embed migrations/*.sql
var migrations embed.FS

func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	c, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid database configuration")
	}
	c.MaxConns = 4
	c.MinConns = 0
	c.HealthCheckPeriod = 30 * time.Second
	c.ConnConfig.ConnectTimeout = 5 * time.Second
	return pgxpool.NewWithConfig(ctx, c)
}

// WaitReady retries pool.Ping with bounded per-attempt timeouts and backoff
// to absorb transient cross-node NetworkPolicy/ipset admission lag on cold pods.
func WaitReady(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("database pool unavailable")
	}
	return waitReady(ctx, pool, waitReadyAttempts, waitReadyTimeout, waitReadyBackoff)
}

func waitReady(ctx context.Context, p pinger, attempts int, timeout, backoff time.Duration) error {
	if p == nil {
		return errors.New("database pool unavailable")
	}
	if attempts < 1 {
		attempts = 1
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		err = p.Ping(attemptCtx)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == attempts-1 {
			break
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}

type Beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

func Migrate(ctx context.Context, c Beginner, zone string) error {
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('labops.backup.migrate'));
 CREATE TABLE IF NOT EXISTS schema_migrations(version text PRIMARY KEY,applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('labops.timezone',$1,true)", zone); err != nil {
			return err
		}
		files, err := migrations.ReadDir("migrations")
		if err != nil {
			return err
		}
		for _, f := range files {
			var applied bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM schema_migrations WHERE version=$1)", f.Name()).Scan(&applied); err != nil {
				return err
			}
			if applied {
				continue
			}
			sql, err := migrations.ReadFile("migrations/" + f.Name())
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("migration %s: %w", f.Name(), err)
			}
			if _, err = tx.Exec(ctx, "INSERT INTO schema_migrations(version) VALUES($1)", f.Name()); err != nil {
				return err
			}
		}
		return nil
	})
}
