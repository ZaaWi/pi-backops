package connectors

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"labops/internal/runtimes"
)

func SignalAccounts(ctx context.Context, client *http.Client, base string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/accounts", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Signal API accounts returned HTTP %d", resp.StatusCode)
	}
	var accounts []string
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&accounts); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(accounts))
	for _, raw := range accounts {
		if n := runtimes.NormalizeSignalNumber(raw); n != "" {
			out = append(out, n)
		}
	}
	return out, nil
}
