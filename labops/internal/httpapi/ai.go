package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"labops/internal/audit"
)

// Register only operations exposed by the authenticated LabOps UI.
func (s *server) aiRoutes(m *http.ServeMux) {
	for _, pattern := range []string{
		"GET /api/ai/models", "GET /api/ai/tasks", "POST /api/ai/tasks",
		"DELETE /api/ai/tasks/{id}", "POST /api/ai/tasks/{id}/run",
		"GET /api/ai/runs", "GET /api/ai/runs/{id}", "POST /api/ai/runs/{id}/cancel",
		"POST /api/providers/openrouter/validate", "POST /api/providers/nvidia/validate",
	} {
		m.HandleFunc(pattern, s.aiControl)
	}
}

func (s *server) aiControl(w http.ResponseWriter, r *http.Request) {
	if raw := r.PathValue("id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
			writeJSONError(w, 400, "invalid ID")
			return
		}
	}
	path := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api"), "/ai")
	token := os.Getenv("AI_CONTROL_TOKEN")
	base := strings.TrimSuffix(os.Getenv("AI_CONTROL_URL"), "/")
	if token == "" || base == "" {
		writeJSONError(w, 503, "AI control unavailable")
		return
	}
	var body io.Reader
	if r.Method != "GET" {
		if r.ContentLength > 65536 {
			writeJSONError(w, 413, "request too large")
			return
		}
		// Audit the request only. Never store provider credentials or task prompts here.
		entry := audit.Entry{Field: r.Method + " " + path, After: mustRaw("requested")}
		if s.st == nil || s.st.AuditOnly(r.Context(), actorOf(r), "ai-control", r.Header.Get("X-Audit-Reason"), []audit.Entry{entry}) != nil {
			writeJSONError(w, 503, "audit unavailable")
			return
		}
		body = r.Body
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, base+"/api/v1"+path, body)
	if err != nil {
		writeJSONError(w, 503, "AI control unavailable")
		return
	}
	if path == "/runs" && r.Method == "GET" {
		// Poll metadata only. Fetch the bounded text when the operator opens a run.
		req.URL.RawQuery = "summary=true"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := *s.httpClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		writeJSONError(w, 502, "AI control unavailable")
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 400, 404, 422:
		writeJSONError(w, resp.StatusCode, "AI control rejected the request")
		return
	case 200, 201, 202:
	default:
		writeJSONError(w, 502, "AI control unavailable")
		return
	}
	if r.Method != "GET" {
		message := "Request completed"
		if strings.HasPrefix(path, "/providers/") {
			message = "Provider access verified"
		}
		writeJSON(w, resp.StatusCode, map[string]string{"message": message})
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil || !json.Valid(data) {
		writeJSONError(w, 502, "invalid AI control response")
		return
	}
	writeJSON(w, 200, json.RawMessage(data))
}
