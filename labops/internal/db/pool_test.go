package db

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

type fakePinger struct {
	fn func(context.Context, int) error
	n  atomic.Int32
}

func (f *fakePinger) Ping(ctx context.Context) error {
	attempt := int(f.n.Add(1))
	return f.fn(ctx, attempt)
}

func TestWaitReadyRecoversFromTransientDialFailure(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	p := &fakePinger{
		fn: func(ctx context.Context, attempt int) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("expected per-attempt deadline on Ping context")
			}
			if attempt < 4 {
				return dialErr
			}
			return nil
		},
	}

	if err := waitReady(t.Context(), p, 10, 50*time.Millisecond, 5*time.Millisecond); err != nil {
		t.Fatalf("expected recovery after transient dial failures, got %v", err)
	}
	if got := p.n.Load(); got != 4 {
		t.Fatalf("expected 4 attempts, got %d", got)
	}
}

func TestWaitReadyExhaustsAttempts(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("i/o timeout")}
	p := &fakePinger{
		fn: func(ctx context.Context, _ int) error {
			return dialErr
		},
	}

	err := waitReady(t.Context(), p, 3, 20*time.Millisecond, 5*time.Millisecond)
	if !errors.Is(err, dialErr) {
		t.Fatalf("expected dial error after exhausted attempts, got %v", err)
	}
	if got := p.n.Load(); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}
}

func TestWaitReadyAbortsImmediatelyOnContextCancel(t *testing.T) {
	t.Run("canceled before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		pool, err := Open(t.Context(), "postgres://127.0.0.1:1/test")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		start := time.Now()
		err = WaitReady(ctx, pool)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("WaitReady took too long on pre-canceled context: %v", elapsed)
		}
	})

	t.Run("canceled during backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		p := &fakePinger{
			fn: func(_ context.Context, attempt int) error {
				if attempt == 1 {
					go func() {
						time.Sleep(10 * time.Millisecond)
						cancel()
					}()
				}
				return errors.New("dial tcp: i/o timeout")
			},
		}

		start := time.Now()
		err := waitReady(ctx, p, 10, 50*time.Millisecond, 5*time.Second)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled during backoff, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("waitReady did not abort promptly during backoff: %v", elapsed)
		}
		if got := p.n.Load(); got != 1 {
			t.Fatalf("expected 1 attempt before cancel, got %d", got)
		}
	})

	t.Run("canceled during ping", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		p := &fakePinger{
			fn: func(attemptCtx context.Context, _ int) error {
				go func() {
					time.Sleep(10 * time.Millisecond)
					cancel()
				}()
				<-attemptCtx.Done()
				return attemptCtx.Err()
			},
		}

		start := time.Now()
		err := waitReady(ctx, p, 10, 5*time.Second, 5*time.Second)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled during ping, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("waitReady did not abort promptly during ping: %v", elapsed)
		}
		if got := p.n.Load(); got != 1 {
			t.Fatalf("expected 1 attempt before cancel, got %d", got)
		}
	})
}
