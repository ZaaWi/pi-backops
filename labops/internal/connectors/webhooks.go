package connectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

type WebhookStatus struct {
	Healthy    bool     `json:"healthy"`
	Configured bool     `json:"callback_configured"`
	Available  bool     `json:"stream_available"`
	IDs        []string `json:"recent_event_ids"`
}

func Webhooks(ctx context.Context, c *http.Client, base string, configured bool) WebhookStatus {
	status := WebhookStatus{Configured: configured, IDs: []string{}}
	base = strings.TrimRight(base, "/")
	if req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil); e == nil {
		if resp, e := c.Do(req); e == nil {
			defer resp.Body.Close()
			var v struct{ OK bool }
			status.Healthy = resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&v) == nil && v.OK
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events?count=20", nil)
	if err != nil {
		return status
	}
	resp, err := c.Do(req)
	if err != nil {
		return status
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status
	}
	var result struct {
		Events []struct {
			ID string `json:"id"`
		} `json:"events"`
	}
	// The receiver accepts up to 1 MiB per webhook and returns the full payloads.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&result); err != nil || result.Events == nil {
		return status
	}
	status.Available = true
	for _, event := range result.Events {
		status.IDs = append(status.IDs, event.ID)
	}
	return status
}
