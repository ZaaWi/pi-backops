package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"labops/internal/dataops"
	"labops/internal/db"
)

type dataopsMemoryStore struct {
	watchdogMemoryStore
}

func (s *dataopsMemoryStore) LoadDurable(_ context.Context, scope string) ([]byte, int64, error) {
	if scope != dataops.Scope || s.fail {
		return nil, 0, errors.New("desired settings unavailable")
	}
	return s.payload, s.version, nil
}

func (s *dataopsMemoryStore) UpdateDurable(ctx context.Context, scope string, apply func(context.Context, []byte, int64) (*db.ConfigChange, error)) error {
	payload, version, err := s.LoadDurable(ctx, scope)
	if err != nil {
		return err
	}
	change, err := apply(ctx, payload, version)
	if err != nil || change == nil {
		return err
	}
	return s.SaveWithAudit(ctx, scope, change.Payload, change.Version, change.Actor, change.Reason, change.Entries)
}

func TestDataOpsUpstreamBadRequest(t *testing.T) {
	const token = "internal-operations-token"
	const generic = "DataOps rejected the settings. Check scheduler values and source configuration."
	for _, tc := range []struct {
		name, body, want string
	}{
		{"detail", `{"error":"invalid Prometheus interval"}`, "invalid Prometheus interval"},
		{"credential", `{"error":"invalid token: ` + token + `"}`, generic},
		{"blank", `{"error":"  "}`, generic},
		{"malformed", `{"error":`, generic},
		{"oversized", `{"error":"` + strings.Repeat("x", 4<<10) + `"}`, generic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()

			client := dataops.New(upstream.URL, token)
			_, err := client.Save(context.Background(), dataops.Update{})
			w := httptest.NewRecorder()
			writeDataopsError(w, err, "")
			var response map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusBadRequest || response["error"] != tc.want {
				t.Fatalf("got status %d and body %s, want HTTP 400 with error %q", w.Code, w.Body, tc.want)
			}
		})
	}
}

func TestDataOpsRuntimeRoutes(t *testing.T) {
	const path = "/api/v2/runtimes/dataops"
	token := rand.Text()
	aiToken := rand.Text()
	var mu sync.Mutex
	var updates, runs int
	cfg := dataops.Runtime{
		Update: dataops.Update{Version: 1, Settings: dataops.Settings{
			QueryTimeoutSeconds: 20, MaxHistoryRuns: 30,
			Sources: dataops.Sources{Prometheus: dataops.Source{Enabled: true, URL: "http://prometheus.test"}},
		}},
		UpdatedAt: time.Now().UTC(),
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Origin") != "" {
			t.Error("invalid operations request headers")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/internal/config":
			writeJSON(w, http.StatusOK, cfg)
		case "PUT /api/internal/config":
			var next dataops.Update
			if !strictBody(r, &next) {
				t.Error("forwarded config was invalid")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if next.Version != cfg.Version {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if next.QueryTimeoutSeconds == 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid query timeout")
				return
			}
			updates++
			next.Version++
			next.MaxHistoryRuns = 30
			cfg.Update = next
			writeJSON(w, http.StatusOK, cfg)
		case "POST /api/internal/pipelines/run":
			runs++
			if runs == 1 {
				w.WriteHeader(http.StatusAccepted)
			} else {
				writeJSONError(w, http.StatusConflict, token)
			}
		default:
			t.Errorf("unexpected operations request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	store := &dataopsMemoryStore{}
	store.afterSave = func() {
		mu.Lock()
		defer mu.Unlock()
		if updates != 1 {
			t.Error("desired settings saved before upstream acceptance")
		}
	}
	s := &server{st: store, dataopsStore: store, mutations: true, dataopsMutations: true}
	routes := s.routes()
	call := func(method, path, body string, internal bool, user, origin, site string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://labops.test"+path, strings.NewReader(body))
		r.Header.Set("X-LabOps-User", user)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		s.guard(routes, internal).ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), token) {
			t.Fatalf("%s %s: status %d, want %d, or unsafe body", method, path, w.Code, want)
		}
		return w
	}
	operator := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return call(method, path, body, false, "operator", "https://labops.test", "same-origin", want)
	}

	w := operator(http.MethodGet, path, "", http.StatusOK)
	var view dataopsView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Configured || view.Config != nil || view.Status != "unconfigured" {
		t.Fatal("unexpected unconfigured response")
	}

	next := cfg.Update
	next.PipelineEnabled = true
	next.PipelineIntervalSeconds = 120
	next.MaxHistoryRuns = 31
	update := string(mustRaw(struct {
		dataops.Update
		Reason string `json:"reason"`
	}{Update: next, Reason: "Enable scheduled collection"}))
	s.dataops = dataops.New(upstream.URL, token, aiToken)
	w = operator(http.MethodGet, path, "", http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || !view.Configured || view.Config == nil || view.Status != "paused" || view.SyncStatus != dataops.SyncUnconfigured {
		t.Fatal("unexpected paused response")
	}
	call(http.MethodPut, path, update, true, "operator", "", "", http.StatusForbidden)
	call(http.MethodPut, path, update, false, "", "", "", http.StatusUnauthorized)
	call(http.MethodPut, path, update, false, "operator", "https://other.test", "same-origin", http.StatusForbidden)
	call(http.MethodPut, path, update, false, "operator", "https://labops.test", "cross-site", http.StatusForbidden)
	operator(http.MethodPut, path, `{"reason":"bad"}`, http.StatusBadRequest)
	unsafe := next
	unsafe.Sources.AIControl = dataops.Source{Enabled: true, URL: "http://ai-control.test/" + aiToken}
	operator(http.MethodPut, path, string(mustRaw(struct {
		dataops.Update
		Reason string `json:"reason"`
	}{unsafe, "Set AI connector"})), http.StatusBadRequest)
	s.dataopsMutations = false
	operator(http.MethodPut, path, update, http.StatusForbidden)
	s.dataopsMutations = true
	operator(http.MethodPost, path+"/run", string(mustRaw(map[string]string{"reason": token})), http.StatusBadRequest)

	store.fail = true
	operator(http.MethodPut, path, update, http.StatusServiceUnavailable)
	operator(http.MethodPost, path+"/run", `{"reason":"Manual collection"}`, http.StatusServiceUnavailable)
	store.fail = false
	if len(store.rows) != 0 {
		t.Fatal("denied requests produced audit rows")
	}

	operator(http.MethodPut, path, update, http.StatusOK)
	operator(http.MethodPut, path, update, http.StatusConflict)
	w = operator(http.MethodGet, path, "", http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Config == nil || view.Config.Version != 2 || view.Status != "active" || view.SyncStatus != dataops.SyncInSync {
		t.Fatal("unexpected active response")
	}
	var desired dataops.Settings
	if err := json.Unmarshal(store.payload, &desired); err != nil || desired != view.Config.Settings || store.version != 2 {
		t.Fatal("stored document differs from upstream acceptance")
	}
	payload := string(store.payload)
	rejected := view.Config.Update
	rejected.QueryTimeoutSeconds = 0
	w = operator(http.MethodPut, path, string(mustRaw(struct {
		dataops.Update
		Reason string `json:"reason"`
	}{rejected, "Invalid scheduler settings"})), http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "invalid query timeout") || string(store.payload) != payload || store.version != 2 || len(store.rows) != 3 {
		t.Fatal("upstream rejection should preserve desired settings and audit history")
	}
	if len(store.rows) != 3 {
		t.Fatalf("expected two settings diffs and a version diff, got %d", len(store.rows))
	}
	for _, row := range store.rows {
		if row.Actor != "operator" || row.Scope != "dataops" || row.Reason != "Enable scheduled collection" {
			t.Fatal("unexpected audit metadata")
		}
		if row.Field == "pipeline_enabled" && (string(row.Before) != "false" || string(row.After) != "true") {
			t.Fatal("incorrect pipeline_enabled diff")
		}
	}
	operator(http.MethodPost, path+"/run", `{"reason":"Manual collection"}`, http.StatusAccepted)
	operator(http.MethodPost, path+"/run", `{"reason":"Manual collection"}`, http.StatusConflict)
	if row := store.rows[3]; row.Field != "pipeline.run" || !strings.Contains(string(row.After), `"requested":true`) {
		t.Fatal("missing pipeline run audit")
	}
	mu.Lock()
	defer mu.Unlock()
	if updates != 1 || runs != 2 || strings.Contains(string(mustRaw(store.rows)), token) ||
		strings.Contains(payload, token) || strings.Contains(payload, aiToken) {
		t.Fatal("unexpected upstream mutations or unsafe audit rows")
	}
}
