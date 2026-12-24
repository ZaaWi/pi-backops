package dataops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"labops/internal/db"
)

type reconcileStore struct {
	payload []byte
	version int64
	t       *testing.T
}

func (s reconcileStore) LoadDurable(_ context.Context, scope string) ([]byte, int64, error) {
	if scope != Scope {
		s.t.Fatalf("unexpected scope %q", scope)
	}
	return s.payload, s.version, nil
}

func (s reconcileStore) UpdateDurable(ctx context.Context, scope string, apply func(context.Context, []byte, int64) (*db.ConfigChange, error)) error {
	payload, version, err := s.LoadDurable(ctx, scope)
	if err != nil {
		return err
	}
	change, err := apply(ctx, payload, version)
	if change != nil {
		s.t.Fatal("reconciler changed the desired document or audit history")
	}
	return err
}

func TestReconcileRestoresSettingsAfterRestart(t *testing.T) {
	const token = "operations-test-token"
	var mu sync.Mutex
	var gets, puts int
	live := Runtime{Update: Update{Version: 1, Settings: Settings{QueryTimeoutSeconds: 5, MaxHistoryRuns: 100}}, UpdatedAt: time.Now().UTC()}
	desired := live.Settings
	desired.PipelineEnabled = true
	desired.PipelineIntervalSeconds = 120
	desired.Sources = Sources{
		Prometheus: Source{Enabled: true, URL: "http://prometheus.test"},
		IoTAPI:     Source{Enabled: true, URL: "http://iot.test"},
		LabOps:     Source{Enabled: true, URL: "http://labops.test"},
		Dimora:     Source{Enabled: true, URL: "http://dimora.test"},
		AIControl:  Source{Enabled: true, URL: "http://ai-control.test"},
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != configPath || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected request to DataOps")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			gets++
		case http.MethodPut:
			puts++
			var update Update
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil || update.Version != live.Version || update.Settings != desired {
				t.Error("reconciler should send the saved settings with the current live version")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			update.Version++
			live.Update = update
		default:
			t.Error("unexpected DataOps HTTP method")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode(live)
	}))
	defer upstream.Close()
	client := New(upstream.URL, token)
	if restored, err := client.Reconcile(t.Context(), reconcileStore{t: t}); err != nil || restored {
		t.Fatalf("unconfigured reconcile = %t, %v", restored, err)
	}
	payload, err := json.Marshal(desired)
	if err != nil {
		t.Fatal(err)
	}
	store := reconcileStore{payload: payload, version: 9, t: t}
	if status := client.SyncStatus(t.Context(), store, live.Settings); status != SyncDrifted {
		t.Fatalf("bootstrap sync status = %s", status)
	}
	if restored, err := client.Reconcile(t.Context(), store); err != nil || !restored {
		t.Fatalf("drifted reconcile = %t, %v", restored, err)
	}
	if restored, err := client.Reconcile(t.Context(), store); err != nil || restored {
		t.Fatalf("in-sync reconcile = %t, %v", restored, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gets != 2 || puts != 1 || live.Settings != desired || live.Version != 2 {
		t.Fatalf("got %d GETs and %d PUTs with version %d", gets, puts, live.Version)
	}
}
