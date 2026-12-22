package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"labops/internal/audit"
	"labops/internal/connectors"
)

func actorOf(r *http.Request) string {
	if actor := strings.TrimSpace(r.Header.Get("X-LabOps-User")); actor != "" {
		return actor
	}
	return "signal-bot"
}
func allowedInternal(method, path string) bool {
	if method == "POST" {
		return path == "/api/alerts/mute" || path == "/api/ai/delivery"
	}
	if method != "GET" && method != "HEAD" {
		return false
	}
	switch path {
	case "/healthz", "/readyz", "/api/alerts", "/api/status/summary", "/api/backups/overview", "/api/overview", podLogsPath:
		return true
	}
	return false
}
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	if len(r.Header.Values("Origin")) > 1 || len(r.Header.Values("Sec-Fetch-Site")) > 1 {
		return false
	}
	if raw := r.Header.Get("Origin"); raw != "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		return strings.EqualFold(raw, scheme+"://"+r.Host)
	}
	return true
}

// Normalize domain aliases before the legacy mux sets wildcard path values.
func canonical(path string) string {
	rest, ok := strings.CutPrefix(path, "/api/v2/")
	if !ok {
		return path
	}
	for _, pair := range [][2]string{{"runtimes/signal-bot/senders", "signal/senders"}, {"connectors/signal/account", "signal/account"}, {"connectors/storage", "backups"}, {"connectors/ai", "providers"}, {"watchdog/alerts", "alerts"}, {"runtimes/ai-gateway", "ai"}, {"runtimes/signal-bot", "control/signal-bot"}, {"audit", "control/audit"}} {
		if rest == pair[0] || strings.HasPrefix(rest, pair[0]+"/") {
			return "/api/" + pair[1] + strings.TrimPrefix(rest, pair[0])
		}
	}
	return "/api/" + rest
}
func (s *server) guard(next http.Handler, internal bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if internal {
			r.Header.Del("X-LabOps-User")
			if !allowedInternal(r.Method, r.URL.Path) {
				writeJSONError(w, 403, "internal route denied")
				return
			}
		} else if canonical(r.URL.Path) == podLogsPath {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		} else if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
			if len(r.Header.Values("X-LabOps-User")) != 1 || strings.TrimSpace(r.Header.Get("X-LabOps-User")) == "" {
				writeJSONError(w, 401, "authentication required")
				return
			}
		}
		if r.URL.RawPath != "" && r.URL.EscapedPath() != r.URL.Path {
			writeJSONError(w, 400, "invalid path")
			return
		}
		r.URL.Path = canonical(r.URL.Path)
		if r.Method == "HEAD" {
			r = r.Clone(r.Context())
			r.Method = "GET"
		}
		if r.Method != "GET" {
			dataopsMutation := r.URL.Path == dataopsPath || r.URL.Path == dataopsPath+"/run"
			if !s.mutations || (dataopsMutation && !s.dataopsMutations) || !sameOrigin(r) {
				writeJSONError(w, 403, "mutation denied")
				return
			}
			if !(internal && r.URL.Path == "/api/ai/delivery") && !prepareMutation(w, r) {
				writeJSONError(w, 400, "expected JSON with an audit reason of at least four characters")
				return
			}
		} else if (strings.HasSuffix(r.URL.Path, "/link") || strings.HasSuffix(r.URL.Path, "/oauth/google/url")) && !sameOrigin(r) {
			writeJSONError(w, 403, "same origin required")
			return
		}
		next.ServeHTTP(w, r)
	})
}
func prepareMutation(w http.ResponseWriter, r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return false
	}
	var body map[string]json.RawMessage
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if !strictBody(r, &body) || body == nil {
		return false
	}
	reason := r.Header.Get("X-Audit-Reason")
	if raw, ok := body["reason"]; ok {
		if json.Unmarshal(raw, &reason) != nil {
			return false
		}
	}
	reason = strings.TrimSpace(reason)
	if !audit.ValidReason(reason) {
		return false
	}
	for key, raw := range body {
		switch strings.ToLower(key) {
		case "key", "prompt", "system_instructions", "value", "client_secret", "auth_code", "secret_access_key", "access_key_id", "restic_password", "rclone_conf", "number":
			var value string
			if json.Unmarshal(raw, &value) == nil && value != "" && strings.Contains(reason, value) {
				return false
			}
		}
	}
	if strings.HasSuffix(r.URL.Path, "/cassetto/connect") {
		var credentials connectors.Credentials
		raw, _ := json.Marshal(body)
		if json.Unmarshal(raw, &credentials) != nil {
			return false
		}
		credentials.Reason = reason
		if !credentials.AuditSafe() {
			return false
		}
	}
	r.Header.Set("X-Audit-Reason", reason)
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/ai/") || strings.HasPrefix(p, "/api/providers/") || strings.HasPrefix(p, "/api/cassetto/") || strings.HasPrefix(p, "/api/backups/") && !strings.Contains(p, "/credentials/") || strings.HasPrefix(p, "/api/jobs/") || strings.HasPrefix(p, "/api/compute/") || strings.HasPrefix(p, "/api/network/") || p == "/api/alerts/mute" || p == dataopsPath || p == dataopsPath+"/run" {
		delete(body, "reason")
	} else {
		body["reason"] = mustRaw(reason)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	return true
}
