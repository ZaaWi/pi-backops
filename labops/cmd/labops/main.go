package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"labops/internal/backups"
	"labops/internal/config"
	"labops/internal/db"
	"labops/internal/httpapi"
	"labops/internal/k8s"

	"github.com/redis/go-redis/v9"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
func run(ctx context.Context, args []string) error {
	worker := len(args) > 0 && args[0] == "backup-worker"
	if !worker && len(args) > 0 && (args[0] != "serve" || len(args) != 1) {
		return errors.New("usage: labops [serve|backup-worker]")
	}
	cfg, err := config.Load(worker)
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, cfg.DSN)
	if err != nil {
		return errors.New("database configuration failed")
	}
	defer pool.Close()
	if err := db.WaitReady(ctx, pool); err != nil {
		if worker {
			return errors.New("backup worker failed: db connect")
		}
		return errors.New("database connection failed")
	}
	if worker {
		syscall.Umask(0077)
		if err := backups.Worker(ctx, args[1:], pool); err != nil {
			return errors.New("backup worker failed: " + backups.WorkerStage(err))
		}
		return nil
	}
	api, err := k8s.New()
	if err != nil {
		return errors.New("Kubernetes configuration failed")
	}
	boot, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if db.Migrate(boot, pool, cfg.Timezone) != nil {
		return errors.New("database migration failed")
	}
	cache := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Username: cfg.RedisUser, Password: cfg.RedisPassword, Protocol: 2, DisableIdentity: true, DialTimeout: 3 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second})
	defer cache.Close()
	return httpapi.Serve(ctx, cfg, api, &db.Store{Pool: pool, Redis: cache})
}
