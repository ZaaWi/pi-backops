package compute

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fixture struct{}

func (fixture) Get(_ context.Context, path string, v any) error {
	switch {
	case strings.HasSuffix(path, "/statefulsets"):
		return json.Unmarshal([]byte(`{"items":[{"metadata":{"name":"worker"},"spec":{"replicas":2},"status":{"readyReplicas":1}}]}`), v)
	case strings.HasSuffix(path, "/cronjobs"):
		return json.Unmarshal([]byte(`{"items":[{"spec":{"suspend":true}}]}`), v)
	case strings.HasSuffix(path, "/services"):
		return errors.New("unavailable")
	}
	return nil
}
func TestInventory(t *testing.T) {
	var o Overview
	Collect(t.Context(), fixture{}, &o, "ns")
	if len(o.Workloads) != 1 || o.Workloads[0].Available != 1 || o.Workloads[0].Desired != 2 || len(o.Warnings) != 1 || len(o.Automations) != 1 || !o.Automations[0].Suspended {
		t.Fatal(o)
	}
}
func TestDynamicNodeQuery(t *testing.T) {
	query := NodeQuery("node_filesystem_size_bytes", `mountpoint="/"`, "offset 24h")
	if strings.Count(query, "offset 24h") != 2 || strings.Contains(query, "nodename=~") {
		t.Fatal(query)
	}
}
