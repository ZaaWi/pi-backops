package httpapi

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestAIControlBoundary(t *testing.T) {
	token, key := rand.Text(), rand.Text()
	t.Setenv("AI_CONTROL_URL", "http://control.test")
	t.Setenv("AI_CONTROL_TOKEN", token)
	store := &watchdogMemoryStore{}
	s := newControlServer(true)
	s.st = store
	var calls int
	s.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-LabOps-User") != "" || r.URL.Host != "control.test" {
			t.Fatal("invalid boundary")
		}
		switch r.URL.Path {
		case "/api/v1/runs":
			if r.URL.RawQuery != "summary=true" {
				t.Error("expected summaries")
			}
			return jsonResponse(200, "[]"), nil
		case "/api/v1/runs/2":
			return jsonResponse(200, `{"output_text":"done","error_text":null,"duration_ms":120,"model_used":"demo"}`), nil
		case "/api/v1/models":
			return jsonResponse(200, `{"aliases":[]}`), nil
		case "/api/v1/providers/nvidia/validate":
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"key":"`+key+`"}` {
				t.Fatal("unexpected validation payload")
			}
			return jsonResponse(422, key), nil
		case "/api/v1/tasks/1/run":
			return jsonResponse(202, "[1]"), nil
		default:
			t.Fatal("unexpected request")
			return nil, nil
		}
	})}
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/api/v2/runtimes/ai-gateway/runs", "", 200},
		{"GET", "/api/v2/runtimes/ai-gateway/runs/2", "", 200},
		{"GET", "/api/v2/runtimes/ai-gateway/models", "", 200},
		{"POST", "/api/v2/connectors/ai/nvidia/validate", `{"key":"` + key + `","reason":"check access"}`, 422},
		{"POST", "/api/v2/runtimes/ai-gateway/tasks/1/run", `{"reason":"manual launch"}`, 202},
		{"POST", "/api/v2/runtimes/ai-gateway/tasks/0/run", `{"reason":"manual launch"}`, 400},
		{"PUT", "/api/control/litellm", `{"reason":"retired route"}`, 404},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LabOps-User", "admin")
		rec := httptest.NewRecorder()
		s.guard(s.routes(), false).ServeHTTP(rec, req)
		if strings.HasSuffix(tc.path, "/runs/2") && !strings.Contains(rec.Body.String(), `"output_text":"done"`) {
			t.Error("missing output")
		}
		if rec.Code != tc.status || strings.Contains(rec.Body.String(), key) || strings.Contains(rec.Body.String(), token) {
			t.Fatalf("unexpected response for %s: %d", tc.path, rec.Code)
		}
	}
	rows, _ := json.Marshal(store.rows)
	if calls != 5 || len(store.rows) != 2 || strings.Contains(string(rows), key) {
		t.Fatal("unexpected forwarding or audit")
	}
}
