package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	assets "labops"
	"labops/internal/k8s"
)

type fakeReader struct{}

type emptyReader struct{}

func (emptyReader) Get(_ context.Context, _ string, _ any) error { return nil }

func TestOverviewCollectionsAreAlwaysArrays(t *testing.T) {
	for _, reader := range []k8s.Reader{emptyReader{}, fakeReader{}} {
		s := &server{api: reader}
		rec := httptest.NewRecorder()
		s.guard(s.routes(), true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"nodes", "workloads", "pods", "services", "automations", "runtime", "warnings"} {
			if _, ok := body[field].([]any); !ok {
				t.Errorf("%s must be an array, got %T", field, body[field])
			}
		}
	}
}

func TestOverviewPodRestarts(t *testing.T) {
	t.Setenv("WATCHDOG_NAMESPACES", "backops")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/namespaces/backops/pods" {
			_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"worker"},"status":{"containerStatuses":[{"restartCount":2},{"restartCount":3}],"initContainerStatuses":[{"restartCount":8}]}},{"metadata":{"name":"pending"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer api.Close()
	s := &server{api: &k8s.Client{BaseURL: api.URL, HTTP: api.Client()}}
	rec := httptest.NewRecorder()
	s.guard(s.routes(), true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	var body struct {
		Pods []struct {
			Name     string
			Restarts *int
		}
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body.Pods) != 2 {
		t.Fatalf("unexpected overview status or pod count: %d, %d", rec.Code, len(body.Pods))
	}
	want := map[string]int{"worker": 5, "pending": 0}
	for _, pod := range body.Pods {
		if count, ok := want[pod.Name]; !ok || pod.Restarts == nil || *pod.Restarts != count {
			t.Errorf("incorrect or missing restart count for %q", pod.Name)
		}
		delete(want, pod.Name)
	}
}

func (fakeReader) Get(_ context.Context, path string, out any) error {
	return errors.New("not configured: " + path)
}

func TestHealthIsReadOnly(t *testing.T) {
	s := &server{api: fakeReader{}}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "read_only") {
		t.Fatalf("health response = %d %q", rec.Code, rec.Body.String())
	}
}

func TestMutationsAreNotExposed(t *testing.T) {
	s := &server{api: fakeReader{}}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/overview", nil)
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d, want 405", method, rec.Code)
		}
	}
}

func TestEmbeddedUIExposesSafeOperatorSurface(t *testing.T) {
	entry, err := assets.UI.ReadFile("ui/dist/index.html")
	if err != nil {
		t.Fatalf("read embedded UI shell: %v", err)
	}
	content := string(entry)
	for _, marker := range []string{
		`<div id="app"></div>`,
		`src="/assets/`,
	} {
		if !strings.Contains(content, marker) {
			t.Errorf("embedded UI shell is missing marker %q", marker)
		}
	}

	var bundle string
	entries, err := assets.UI.ReadDir("ui/dist/assets")
	if err != nil {
		t.Fatalf("read embedded UI assets: %v", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		data, err := assets.UI.ReadFile("ui/dist/assets/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		bundle += string(data)
	}
	for _, marker := range []string{
		"Cluster at a glance",
		"/api/v2/runtimes/dataops",
		"Run Pipeline Now",
		"Read-only mode",
		"Operator mode",
		"searchInput",
		"refreshButton",
		"/api/overview",
		"/api/control",
		"/api/watchdog",
		"/api/backups/overview",
		"/api/backups/credentials/status",
		"/api/backups/credentials/connect",
		"/api/backups/oauth/google/url",
		"Download Recovery Bundle",
		"Connect Cloud Storage",
		"Run Full Backup",
		"Copy restore command",
		"Save Watchdog Policy",
		"Send Test Alert",
		"Signal notification tiers",
		"Trusted network devices",
		"Watch join/leave",
		"Add trusted device",
		"Manage keys", "Make default", "Filter shortlist", "Save + Signal", "Save only", "Signal only",
		"AI Gateway",
		"AI Tasks",
		"AI Runs",
		"Model Catalog / Whitelist",
		"Models & Routing",
		"Explicit Fallback",
		"Tool Profile (MCP)",
		"Context Profile",
		"Test Connection",
		"A change reason is always required.",
	} {
		if !strings.Contains(bundle, marker) {
			t.Errorf("embedded UI bundle is missing marker %q", marker)
		}
	}
	if strings.Contains(content, "method=\"post\"") || strings.Contains(content, "method=\"put\"") || strings.Contains(bundle, "method=\"post\"") || strings.Contains(bundle, "<form") {
		t.Error("embedded UI must not advertise mutating forms")
	}
}

func TestInnerServerServesEmbeddedSPAAndAssets(t *testing.T) {
	s := &server{api: fakeReader{}}
	h := s.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET / content-type = %q, want text/html", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("GET / cache-control = %q, want no-cache (avoid stale UI shells)", cc)
	}
	if build := rec.Header().Get("X-LabOps-Build"); build == "" {
		t.Error("GET / missing X-LabOps-Build header")
	}
	shell := rec.Body.String()
	for _, marker := range []string{`<div id="app"></div>`, `src="/assets/`} {
		if !strings.Contains(shell, marker) {
			t.Errorf("served shell missing %q", marker)
		}
	}

	type asset struct{ href string }
	var assets []asset
	re := regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`)
	for _, m := range re.FindAllStringSubmatch(shell, -1) {
		assets = append(assets, asset{href: m[1]})
	}
	if len(assets) == 0 {
		t.Fatal("served shell references no assets")
	}
	for _, a := range assets {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, a.href, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", a.href, rec.Code)
		}
		if len(rec.Body.Bytes()) == 0 {
			t.Errorf("GET %s served empty body", a.href)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("GET %s cache-control = %q, want immutable", a.href, cc)
		}
		if rec.Header().Get("X-LabOps-Build") == "" {
			t.Errorf("GET %s missing X-LabOps-Build header", a.href)
		}
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST / = %d, want 404 (UI shell must not accept mutations)", rec.Code)
	}
}

func TestEmbeddedUIHasHashedAssetsOnly(t *testing.T) {
	entry, err := assets.UI.ReadFile("ui/dist/index.html")
	if err != nil {
		t.Fatalf("read embedded UI shell: %v", err)
	}
	content := string(entry)
	for _, token := range []string{`/src/main.tsx`, `/assets/index.css`} {
		if strings.Contains(content, token) {
			t.Errorf("embedded UI shell must not reference dev-time asset %q", token)
		}
	}
}

func TestHealthResponseHasNoBodyLeak(t *testing.T) {
	s := &server{api: fakeReader{}}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("read health response: %v", err)
	}
	if strings.Contains(string(body), "token") || strings.Contains(string(body), "secret") {
		t.Fatalf("health response contains sensitive marker: %q", body)
	}
}

func TestWriteJSONNeverSilentlyDropsEncodeError(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, 200, map[string]any{"val": json.RawMessage("")})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("writeJSON with empty RawMessage should 500, got %d (likely empty 200 body)", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "encoding error") {
		t.Fatalf("writeJSON error body = %q, want encoding error", body)
	}
}
