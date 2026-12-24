package dataops

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"labops/internal/db"
)

const (
	Scope = "dataops"

	SyncInSync       = "in_sync"
	SyncDrifted      = "drifted"
	SyncUnreachable  = "unreachable"
	SyncUnconfigured = "unconfigured"
)

// Store keeps the desired settings in PostgreSQL. The live version is used
// for optimistic locking and recorded separately from the desired settings.
type Store interface {
	LoadDurable(context.Context, string) ([]byte, int64, error)
	UpdateDurable(context.Context, string, func(context.Context, []byte, int64) (*db.ConfigChange, error)) error
}

func (c *Client) DecodeDesired(payload []byte) (*Settings, error) {
	if payload == nil {
		return nil, nil
	}
	var desired *Settings
	if err := json.Unmarshal(payload, &desired); err != nil || desired == nil || !c.SafeSettings(*desired) {
		return nil, errors.New("invalid DataOps desired settings")
	}
	return desired, nil
}

func (c *Client) SyncStatus(ctx context.Context, store Store, live Settings) string {
	if store == nil {
		return SyncUnreachable
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	payload, _, err := store.LoadDurable(ctx, Scope)
	if err != nil {
		return SyncUnreachable
	}
	desired, err := c.DecodeDesired(payload)
	switch {
	case err != nil:
		return SyncUnreachable
	case desired == nil:
		return SyncUnconfigured
	case *desired != live:
		return SyncDrifted
	default:
		return SyncInSync
	}
}
