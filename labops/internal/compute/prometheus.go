package compute

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
)

// Join exporter instance labels to uname rather than hardcoding node IPs.
func NodeQuery(metric, selector, offset string) string {
	if selector == "" {
		selector = `job="node-exporter"`
	} else {
		selector += `,job="node-exporter"`
	}
	return `max by (nodename) (` + metric + `{` + selector + `} ` + offset + ` * on (instance,job) group_left(nodename) node_uname_info{job="node-exporter"} ` + offset + `)`
}
func Query(ctx context.Context, client *http.Client, base string, query string) (map[string]float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?"+url.Values{"query": {query}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Prometheus HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Status != "success" || payload.Data.ResultType != "vector" {
		return nil, fmt.Errorf("invalid Prometheus vector")
	}
	out := map[string]float64{}
	for _, row := range payload.Data.Result {
		node := row.Metric["nodename"]
		if node == "" || len(row.Value) != 2 {
			continue
		}
		var raw string
		if err := json.Unmarshal(row.Value[1], &raw); err != nil {
			return nil, err
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, fmt.Errorf("invalid %s sample", node)
		}
		out[node] = v
	}
	return out, nil
}
