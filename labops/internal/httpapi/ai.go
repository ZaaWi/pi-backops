package httpapi

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"labops/internal/audit"
	"labops/internal/runtimes"
)

// Register only operations exposed by the authenticated LabOps UI.
func (s *server) aiRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/ai/delivery", s.aiDelivery)
	for _, pattern := range []string{
		"GET /api/providers/{provider}/profiles", "PUT /api/providers/{provider}/profiles",
		"GET /api/providers/{provider}/pins", "PUT /api/providers/{provider}/pins",
		"POST /api/ai/tasks/{id}/enable", "DELETE /api/ai/tasks/{id}/permanent",
		"GET /api/providers", "PUT /api/providers/{provider}/key", "POST /api/providers/{provider}/check", "GET /api/providers/{provider}/models", "GET /api/providers/openrouter/stats",
		"POST /api/ai/models", "PUT /api/ai/models/{alias...}", "DELETE /api/ai/models/{alias...}", "PUT /api/ai/tasks/{id}", "GET /api/ai/context-sources",
		"GET /api/ai/models", "GET /api/ai/tasks", "POST /api/ai/tasks",
		"DELETE /api/ai/tasks/{id}", "POST /api/ai/tasks/{id}/run",
		"GET /api/ai/runs", "GET /api/ai/runs/{id}", "POST /api/ai/runs/{id}/cancel",
	} {
		m.HandleFunc(pattern, s.aiControl)
	}
}

func (s *server) aiControl(w http.ResponseWriter, r *http.Request) {
	if alias := r.PathValue("alias"); alias != "" && !aiAlias.MatchString(alias) {
		writeJSONError(w, 400, "invalid alias")
		return
	}
	if p := r.PathValue("provider"); p != "" && p != "openrouter" && p != "nvidia" && p != "opencode" && p != "ollama" {
		writeJSONError(w, 400, "invalid provider")
		return
	}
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
	if strings.HasSuffix(path, "/models") {
		if filter := r.URL.Query().Get("filter"); filter == "free" || filter == "paid" {
			req.URL.RawQuery = "filter=" + filter
		}
	}
	if path == "/tasks" && r.Method == "GET" {
		req.URL.RawQuery = "scope=all"
	}
	if strings.HasSuffix(path, "/stats") || strings.HasSuffix(path, "/check") {
		q := req.URL.Query()
		if label := r.URL.Query().Get("profile"); label != "" {
			q.Set("profile", label)
			req.URL.RawQuery = q.Encode()
		}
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
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		code := resp.StatusCode
		if code < 400 || code > 599 {
			code = 502
		}
		msg := "AI control rejected the request"
		var detail struct{ Error string }
		if !strings.HasSuffix(path, "/key") && json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&detail) == nil && len(detail.Error) > 0 && !strings.Contains(detail.Error, token) {
			msg = detail.Error
		}
		writeJSONError(w, code, msg)
		return
	}
	if r.Method != "GET" {
		message := "Request completed"
		if strings.HasSuffix(path, "/key") {
			message = "Key saved. Test connection to verify."
		}
		if strings.HasSuffix(path, "/check") {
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

var aiAlias = regexp.MustCompile(`^(opencode/)?[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// Only the operator's Watchdog policy can select recipients. An explicit
// subset must still be authorized for task content at dispatch time.
func taskRecipients(mode, account string, senders []runtimes.AllowedSender, legacy string) []string {
	allowed := map[string]bool{account: true}
	candidates := []string{}
	if mode == "all" || mode == "self" {
		candidates = append(candidates, account)
	}
	for _, raw := range strings.FieldsFunc(legacy, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		senders = append(senders, runtimes.AllowedSender{Enabled: true, Number: raw})
	}
	for _, sender := range senders {
		n := runtimes.NormalizeSignalNumber(sender.Number)
		if !sender.Enabled || n == "" {
			continue
		}
		allowed[n] = true
		if (mode == "all" || mode == "authorized") && n != account {
			candidates = append(candidates, n)
		}
	}
	if mode != "self" && mode != "authorized" && mode != "all" {
		candidates = strings.Split(mode, ",")
	}
	seen := map[string]bool{}
	result := []string{}
	for _, raw := range candidates {
		n := strings.TrimSpace(raw)
		if !allowed[n] {
			return nil
		}
		if !seen[n] {
			result = append(result, n)
			seen[n] = true
		}
	}
	return result
}

func (s *server) aiDelivery(w http.ResponseWriter, r *http.Request) {
	token := os.Getenv("AI_CONTROL_TOKEN")
	if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 || r.Header.Get("X-LabOps-User") != "" {
		w.WriteHeader(403)
		return
	}
	var body struct{ Text string }
	if !strictBody(r, &body) || body.Text == "" || len(body.Text) > 32768 {
		w.WriteHeader(400)
		return
	}
	if s.writer == nil || s.signalURL == "" {
		w.WriteHeader(503)
		return
	}
	if s.watchdog == nil || s.watchdog.initializationPending() {
		w.WriteHeader(503)
		return
	}
	mode := s.watchdog.policySnapshot().Recipients
	doc, data, _, e := s.readAllowedSenders(r.Context())
	account := runtimes.NormalizeSignalNumber(string(data["signal-account"]))
	if e != nil || account == "" {
		w.WriteHeader(503)
		return
	}
	var legacy string
	if mode != "self" {
		cm, _, err := s.writer.GetConfigMap(r.Context(), integrationsNamespace(), "signal-bot-config")
		if err != nil {
			w.WriteHeader(503)
			return
		}
		legacy = cm["allowed-numbers"]
	}
	recipients := taskRecipients(mode, account, doc.Senders, legacy)
	if len(recipients) == 0 {
		w.WriteHeader(503)
		return
	}
	b, _ := json.Marshal(map[string]any{"number": account, "recipients": recipients, "message": body.Text})
	req, e := http.NewRequestWithContext(r.Context(), "POST", strings.TrimRight(s.signalURL, "/")+"/v2/send", bytes.NewReader(b))
	if e != nil {
		w.WriteHeader(503)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	c := *s.httpClient()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := c.Do(req)
	if e != nil {
		w.WriteHeader(502)
		return
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		w.WriteHeader(502)
		return
	}
	w.WriteHeader(204)
}
