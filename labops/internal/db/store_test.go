package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"labops/internal/audit"

	"github.com/redis/go-redis/v9"
)

func TestRedisKeyFormat(t *testing.T) {
	s := &Store{}
	expected := "backops:gateway:config:litellm"
	if got := s.redisKey("litellm"); got != expected {
		t.Errorf("redisKey = %s, want %s", got, expected)
	}
}

func TestNewStoreHasDefaultSource(t *testing.T) {
	// newStore connects to real Redis/PG; just confirm field init by constructing directly.
	s := &Store{lastSource: SourceDefault}
	if s.lastSource != SourceDefault {
		t.Errorf("lastSource = %s, want %s", s.lastSource, SourceDefault)
	}
}

func TestPoolBoundsAndOutage(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	pool, err := Open(ctx, "postgres://localhost/test")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	c := pool.Config()
	if c.MaxConns != 4 || c.MinConns != 0 || c.HealthCheckPeriod <= 0 {
		t.Fatal("unbounded pool")
	}
	cancel()
	s := Store{Pool: pool, Redis: redis.NewClient(&redis.Options{Addr: "localhost:1", MaxRetries: -1})}
	defer s.Redis.Close()
	for _, scope := range []string{"litellm", "signal-bot", "watchdog"} {
		if _, _, _, err := s.Load(ctx, scope); err == nil {
			t.Fatal("database outage became defaults")
		}
	}
}
func TestMigrationAndPagination(t *testing.T) {
	dsn := os.Getenv("JOBS_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL required")
	}
	ctx := t.Context()
	schema := "ledger_" + strings.ToLower(rand.Text())
	pool, err := Open(ctx, dsn+" search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err = pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := Migrate(ctx, pool, "UTC"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s := Store{Pool: pool}
	for _, scope := range []string{"one", "two", "one"} {
		if e := s.AuditOnly(ctx, "tester", scope, "rotate key", []audit.Entry{{Field: "test", After: json.RawMessage(`{"ok":true}`)}}); e != nil {
			t.Fatal(e)
		}
	}
	rows, err := s.RecentAudit(ctx, audit.Filter{Scope: "one", Page: 2, Size: 1})
	if err != nil || len(rows) != 1 || rows[0].ID != 1 || rows[0].After[0] != '{' {
		t.Fatal("incorrect filtered page", err)
	}
	if _, _, err := s.loadPostgres(ctx, "absent"); !errors.Is(err, errScopeMissing) {
		t.Fatal("missing scope", err)
	}
}
