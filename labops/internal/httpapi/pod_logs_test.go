package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"labops/internal/k8s"
)

func TestInternalPodLogs(t *testing.T) {
	const base = podLogsPath + "?namespace=backops&pod=worker-1"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/v1/namespaces/backops/pods/worker-1/log" ||
			q.Get("limitBytes") != "32768" || q.Has("follow") {
			t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL)
		}
		switch q.Get("tailLines") {
		case "50":
			if q.Has("container") || q.Get("previous") != "false" {
				t.Errorf("unexpected defaults: %s", q)
			}
			_, _ = io.WriteString(w, "started\nsk-demo123 Bearer demo.token\npassword=\"two words\"\n-----BEGIN PRIVATE KEY-----\nkey contents\n-----END PRIVATE KEY-----\n")
		case "1":
			_, _ = io.WriteString(w, "one\ntwo\n")
		case "99":
			_, _ = io.WriteString(w, "started\n"+strings.Repeat("<", 6000)+"\n")
		case "100":
			if q.Get("container") != "app" || q.Get("previous") != "true" {
				t.Errorf("unexpected log options: %s", q)
			}
			_, _ = io.WriteString(w, "started\n"+strings.Repeat("<\x00\n", 10000))
		default:
			t.Errorf("unexpected log tail: %s", q)
		}
	}))
	defer api.Close()

	s := &server{logs: &k8s.Client{BaseURL: api.URL, HTTP: api.Client()}}
	routes := s.routes()
	internal := s.guard(routes, true)
	for _, tt := range []struct {
		query, want string
		truncated   bool
	}{
		{"", "started\n[REDACTED] [REDACTED]\n[REDACTED]\n[REDACTED]\n", false},
		{"&tail=-9", "one\n", true},
		{"&tail=999&container=app&previous=true", "", true},
		{"&tail=99", "started\n", true},
	} {
		rec := httptest.NewRecorder()
		internal.ServeHTTP(rec, httptest.NewRequest("GET", base+tt.query, nil))
		var body podLogResponse
		if rec.Code != 200 || rec.Body.Len() > maxLogBody || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
			(tt.want != "" && body.Logs != tt.want) || body.Truncated != tt.truncated || strings.Count(body.Logs, "\n") > 100 {
			t.Fatalf("unexpected log response: %d (%d bytes)", rec.Code, rec.Body.Len())
		}
	}
	for _, path := range []string{
		podLogsPath, podLogsPath + "?namespace=database&pod=worker",
		podLogsPath + "?namespace=backops&pod=app.internal", base + "&pod=other",
		base + "&tail=1.5", base + "&previous=maybe", base + "&container=", base + "&follow=true",
	} {
		rec := httptest.NewRecorder()
		internal.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 400 {
			t.Errorf("invalid query %s returned %d", path, rec.Code)
		}
	}
	request := httptest.NewRequest("GET", "/api/v2/internal/pods/logs", nil)
	request.Header.Set("X-LabOps-User", "operator")
	rec := httptest.NewRecorder()
	s.guard(routes, false).ServeHTTP(rec, request)
	if rec.Code != 404 {
		t.Fatalf("ingress alias returned %d", rec.Code)
	}
}
