package httpapi

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"labops/internal/jobs"
	"labops/internal/runtimes"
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
		case "/api/v1/providers/gemini/profiles":
			return jsonResponse(200, "[]"), nil
		case "/api/v1/providers/nvidia/key":
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"key":"`+key+`"}` {
				t.Fatal("unexpected rotation payload")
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
		{"GET", "/api/v2/connectors/ai/gemini/profiles", "", 200},
		{"GET", "/api/v2/connectors/ai/unknown/profiles", "", 400},
		{"PUT", "/api/v2/connectors/ai/nvidia/key", `{"key":"` + key + `","reason":"check access"}`, 422},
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
	if calls != 6 || len(store.rows) != 2 || strings.Contains(string(rows), key) {
		t.Fatal("unexpected forwarding or audit")
	}
}

func TestTaskRecipients(t *testing.T) {
	const self = "+12025550101"
	const other = "+12025550102"
	rows := []runtimes.AllowedSender{{Enabled: true, Number: other}, {Enabled: false, Number: "+12025550103"}}
	for mode, want := range map[string]string{"self": self, "all": self + "," + other, "authorized": other, other: other, "+12025550103": ""} {
		if strings.Join(taskRecipients(mode, self, rows, other), ",") != want {
			t.Fatal("incorrect audience")
		}
	}
}

func TestTaskDeliveryUsesWatchdogPolicy(t *testing.T) {
	token := rand.Text()
	t.Setenv("AI_CONTROL_TOKEN", token)
	writer := newStatefulControlWriter()
	writer.secrets["integrations/signal-bot-runtime"] = map[string][]byte{"signal-account": []byte("+12025550101"), "allowed-numbers": []byte("+12025550102")}
	writer.configmaps["integrations/signal-bot-config"] = map[string]string{}
	s := newControlServer(true)
	s.writer = writer
	s.watchdog = newWatchdog(nil, nil, "")
	s.signalURL = "http://signal.internal"
	called := 0
	s.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body struct{ Recipients []string }
		if r.URL.Path != "/v2/send" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Recipients) != 2 {
			t.Fatal("invalid delivery")
		}
		called++
		return jsonResponse(201, "{}"), nil
	})}
	req := httptest.NewRequest("POST", "/api/ai/delivery", strings.NewReader(`{"text":"test"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.guard(s.routes(), true).ServeHTTP(rec, req)
	if rec.Code != 204 || called != 1 {
		t.Fatalf("delivery failed: %d", rec.Code)
	}
}

func TestAIJobsAndProfiles(t *testing.T) {
	t.Setenv("AI_CONTROL_URL", "http://control.test")
	t.Setenv("AI_CONTROL_TOKEN", "test-token")
	s := newControlServer(true)
	s.st = &watchdogMemoryStore{}
	s.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/v1/runs?summary=true":
			return jsonResponse(200, `[
    {"id":4,"task_id":1,"task_name":"Queued","status":"queued","created_at":"2026-01-01T01:00:00Z"},
    {"id":3,"task_id":2,"task_name":"Timed out","status":"timed_out","created_at":"2026-01-01T00:00:00Z","tokens_in":20,"opencode_session_id":"ses_demo","execution_mode":"agent"}
   ]`), nil
		case "GET /api/v1/runs/3":
			return jsonResponse(200, `{"output_text":"**Markdown**","provider":"ollama","model_used":"local-fast","fallback_triggered":true,"fallback_reason":"Primary refused","mcp_profile_name":"observability","mcp_tools_used":["get_cluster_summary"],"context_sources_used":["labops.cluster_summary"],"opencode_last_event":{"type":"session.status","status":"retry","message":"Free usage limit reached"}}`), nil
		case "POST /api/v1/runs/4/cancel":
			return jsonResponse(200, `true`), nil
		case "POST /api/v1/profiles/context":
			payload, _ := io.ReadAll(r.Body)
			if strings.Contains(string(payload), "reason") {
				t.Error("audit reason forwarded")
			}
			return jsonResponse(201, `{"id":2}`), nil
		default:
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL)
			return jsonResponse(404, `{}`), nil
		}
	})}
	h := s.guard(s.routes(), false)
	request := func(method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "https://labops.test"+path, strings.NewReader(body))
		r.Header.Set("X-LabOps-User", "operator")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: status %d, body %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	var page jobs.Page
	raw := request("GET", "/api/v2/jobs?source=ai", "", 200)
	if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Active) != 1 || len(page.History) != 1 ||
		page.Active[0].ID != "ai:4" || page.Active[0].ExecutionMode != "" || page.History[0].Status != "timed_out" ||
		page.History[0].SessionID != "ses_demo" || page.History[0].ExecutionMode != "agent" {
		t.Fatal(raw, err)
	}
	raw = request("GET", "/api/v2/jobs?source=ai&status=timed_out", "", 200)
	if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Active) != 0 || page.Total != 1 {
		t.Fatal(raw, err)
	}
	raw = request("GET", "/api/v2/jobs/ai:3", "", 200)
	for _, value := range []string{"**Markdown**", "ollama", "local-fast", "fallback_triggered", "Primary refused",
		"observability", "get_cluster_summary", "labops.cluster_summary", "Free usage limit reached"} {
		if !strings.Contains(raw, value) {
			t.Fatalf("missing %q in AI run details: %s", value, raw)
		}
	}
	request("POST", "/api/v2/jobs/ai:4/cancel", `{"reason":"cancel run"}`, 200)
	if raw := request("POST", "/api/v2/runtimes/ai-gateway/profiles/context", `{"name":"sample","sources":[],"reason":"create profile"}`, 201); !strings.Contains(raw, `"id":2`) {
		t.Fatal(raw)
	}
}
