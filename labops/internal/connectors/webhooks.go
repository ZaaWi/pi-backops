package connectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/redis/go-redis/v9"
)

type Stream interface {
	XRevRangeN(context.Context, string, string, string, int64) *redis.XMessageSliceCmd
}
type WebhookStatus struct {
	Healthy    bool     `json:"healthy"`
	Configured bool     `json:"callback_configured"`
	Available  bool     `json:"stream_available"`
	IDs        []string `json:"recent_event_ids"`
}

func Webhooks(ctx context.Context, c *http.Client, base string, stream Stream, configured bool) WebhookStatus {
	status := WebhookStatus{Configured: configured, IDs: []string{}}
	if req, e := http.NewRequestWithContext(ctx, "GET", base+"/healthz", nil); e == nil {
		if resp, e := c.Do(req); e == nil {
			defer resp.Body.Close()
			var v struct{ OK bool }
			status.Healthy = resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&v) == nil && v.OK
		}
	}
	events, err := stream.XRevRangeN(ctx, "integrations:events", "+", "-", 20).Result()
	if err == nil {
		status.Available = true
		for _, e := range events {
			status.IDs = append(status.IDs, e.ID)
		}
	}
	return status
}
