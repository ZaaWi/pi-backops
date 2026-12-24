package dataops

import (
	"context"
	"errors"
	"log"
	"time"

	"labops/internal/db"
)

// Reconcile restores the desired settings using DataOps' current live version.
func (c *Client) Reconcile(ctx context.Context, store Store) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	restored := false
	err := store.UpdateDurable(ctx, Scope, func(ctx context.Context, payload []byte, _ int64) (*db.ConfigChange, error) {
		desired, err := c.DecodeDesired(payload)
		if err != nil || desired == nil {
			return nil, err
		}
		live, err := c.Config(ctx)
		if err != nil || live.Settings == *desired {
			return nil, err
		}
		saved, err := c.Save(ctx, Update{Version: live.Version, Settings: *desired})
		if err != nil {
			return nil, err
		}
		if saved.Settings != *desired {
			return nil, errors.New("DataOps returned settings that differ from desired settings")
		}
		restored = true
		return nil, nil
	})
	return restored, err
}

func (c *Client) RunReconciler(ctx context.Context, store Store) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	failed := false
	for ctx.Err() == nil {
		restored, err := c.Reconcile(ctx, store)
		switch {
		case err != nil && !failed && ctx.Err() == nil:
			log.Print("DataOps config reconciliation failed")
		case restored && err == nil:
			log.Print("DataOps config drift corrected from saved settings")
		}
		failed = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
