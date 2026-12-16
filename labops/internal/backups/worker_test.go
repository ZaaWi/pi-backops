package backups

import (
	"context"
	"errors"
	"strings"
	"testing"

	"labops/internal/db"
)

func TestWorkerStageErrorHidesUnderlyingSecrets(t *testing.T) {
	raw := errors.New("failed to connect to `postgres://user:supersecret@10.0.0.1:5432/appdb`")
	err := workerFail("db connect", raw)
	if got := err.Error(); got != "backup worker failed: db connect" {
		t.Fatalf("unexpected error string: %q", got)
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("stage error leaked underlying error: %q", err.Error())
	}
	if got := WorkerStage(err); got != "db connect" {
		t.Fatalf("expected stage %q, got %q", "db connect", got)
	}
	if !errors.Is(err, raw) {
		t.Fatal("expected Unwrap to preserve sentinel matching")
	}
	if got := WorkerStage(raw); got != "unknown" {
		t.Fatalf("expected fallback stage %q, got %q", "unknown", got)
	}
}

func TestWorkerClassifiesArgsAndDBConnect(t *testing.T) {
	if err := Worker(t.Context(), []string{"--no-such-flag"}, nil); WorkerStage(err) != "args" {
		t.Fatalf("expected args stage, got %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pool, err := db.Open(t.Context(), "postgres://user:secretpassword@127.0.0.1:1/test")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	err = Worker(ctx, []string{"--run-id", "r1", "--target", "t1"}, pool)
	if got := WorkerStage(err); got != "db connect" {
		t.Fatalf("expected db connect stage, got %q (%v)", got, err)
	}
	if strings.Contains(err.Error(), "secretpassword") {
		t.Fatalf("error leaked secret: %q", err.Error())
	}
}
