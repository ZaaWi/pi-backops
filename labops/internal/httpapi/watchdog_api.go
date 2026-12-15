package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"labops/internal/audit"
	"labops/internal/db"
	"labops/internal/network"
	alarm "labops/internal/watchdog"
)

func (w *watchdog) snapshot(since int64, deliveryOnly bool, readOnly bool) map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.policy.Clone()
	alerts := []AlertEvent{}
	checks := []watchdogCheck{}
	cursor := int64(0)
	ids := []string{}
	for _, a := range w.alerts {
		if a.Timestamp < since {
			continue
		}
		if a.Timestamp > cursor {
			cursor = a.Timestamp
			ids = nil
		}
		if a.Timestamp == cursor {
			ids = append(ids, a.ID)
		}
		if !deliveryOnly || p.NotifySeverities[a.Severity] {
			alerts = append(alerts, a)
		}
	}
	for _, id := range alarm.Order {
		if c, ok := w.checks[id]; ok {
			checks = append(checks, c)
		}
	}
	sort.Strings(ids)
	clients, clientErr := connectedClients(w.lastInput.State, time.Now().Unix(), p)
	clientError := ""
	if clientErr != nil {
		clientError = clientErr.Error()
		clients = []network.DeviceClient{}
	}
	result := map[string]any{"clients": clients, "clients_error": clientError, "sampled_at": w.lastSample, "policy": p, "checks": checks, "alerts": alerts, "version": w.version, "source": w.source, "readOnly": readOnly || w.initializing, "cursor": map[string]any{"timestamp": cursor, "ids": ids}}
	if deliveryOnly {
		result["config"] = p
	}
	return result
}
func (s *server) watchdogHandler(w http.ResponseWriter, r *http.Request) {
	if s.watchdog == nil {
		writeJSONError(w, 503, "watchdog unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, s.watchdog.snapshot(0, false, !s.mutations))
	case http.MethodPut:
		if !s.mutations {
			writeJSONError(w, 403, "read-only mode: LABOPS_MUTATIONS is not enabled")
			return
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&body); err != nil {
			writeJSONError(w, 400, "invalid request JSON")
			return
		}
		var reason string
		if err := json.Unmarshal(body["reason"], &reason); err != nil || !validReason(reason) {
			writeJSONError(w, 400, "a change reason of at least 4 characters is required")
			return
		}
		var version *int64
		if value, ok := body["version"]; ok {
			var v int64
			if json.Unmarshal(value, &v) != nil {
				writeJSONError(w, 400, "invalid version")
				return
			}
			version = &v
		}
		raw := body["policy"]
		if raw == nil {
			delete(body, "reason")
			delete(body, "version")
			raw, _ = json.Marshal(body)
		} else {
			for key := range body {
				if key != "policy" && key != "reason" && key != "version" {
					writeJSONError(w, 400, "unknown request field")
					return
				}
			}
		}
		p, err := alarm.Decode(raw)
		if err != nil {
			writeJSONError(w, 400, "validation: "+safeError(err))
			return
		}
		result, status, err := s.saveWatchdogPolicy(r.Context(), p, version, actorOf(r), strings.TrimSpace(reason))
		if err != nil {
			writeJSONError(w, status, safeError(err))
			return
		}
		writeJSON(w, 200, result)
	default:
		writeJSONError(w, 405, "GET or PUT only")
	}
}
func (s *server) saveWatchdogPolicy(ctx context.Context, p alarm.Policy, expected *int64, actor, reason string) (controlResult, int, error) {
	if s.st == nil || s.watchdog == nil {
		return controlResult{}, 503, fmt.Errorf("watchdog store unavailable")
	}
	if !validReason(reason) {
		return controlResult{}, 400, fmt.Errorf("a change reason of at least 4 characters is required")
	}
	if err := alarm.Validate(p); err != nil {
		return controlResult{}, 400, err
	}
	if s.watchdog.initializationPending() {
		return controlResult{}, 503, fmt.Errorf("watchdog policy migration is still initializing")
	}
	s.watchdogControlMu.Lock()
	defer s.watchdogControlMu.Unlock()
	raw, version, _, err := s.st.Load(ctx, "watchdog")
	if err != nil {
		return controlResult{}, 503, fmt.Errorf("policy read failed: %w", err)
	}
	if expected != nil && *expected != version {
		return controlResult{}, 409, fmt.Errorf("policy changed; reload before saving")
	}
	before, _, err := alarm.Migrate(raw)
	if err != nil {
		return controlResult{}, 503, fmt.Errorf("stored policy invalid: %w", err)
	}
	p.AlarmDefaultsApplied = before.AlarmDefaultsApplied
	entries := diffDocs(alarm.PolicyDoc(before), alarm.PolicyDoc(p))
	if len(entries) == 0 {
		entries = []audit.Entry{{Field: "policy", Before: mustRaw(before), After: mustRaw(p)}}
	}
	payload, _ := json.Marshal(p)
	if err := s.st.SaveWithAudit(ctx, "watchdog", payload, version+1, actor, reason, entries); err != nil {
		return controlResult{}, 503, fmt.Errorf("policy commit failed: %w", err)
	}
	s.watchdog.setPolicy(p, version+1, db.SourceRedis)
	return controlResult{Scope: "watchdog", Version: version + 1, Applied: true, AuditRows: len(entries), Message: "Watchdog policy saved and applied"}, 200, nil
}
func (s *server) writeWatchdogDoc(w http.ResponseWriter, r *http.Request, doc map[string]any, actor, reason string) {
	raw, err := json.Marshal(doc)
	if err != nil {
		writeJSONError(w, 400, "invalid policy")
		return
	}
	p, err := alarm.Decode(raw)
	if err != nil {
		writeJSONError(w, 400, "validation: "+safeError(err))
		return
	}
	result, status, err := s.saveWatchdogPolicy(r.Context(), p, nil, actor, reason)
	if err != nil {
		writeJSONError(w, status, safeError(err))
		return
	}
	writeJSON(w, 200, result)
}
func (s *server) alertsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, 405, "GET only")
		return
	}
	if s.watchdog == nil {
		writeJSONError(w, 503, "watchdog unavailable")
		return
	}
	since := int64(0)
	if raw := r.URL.Query().Get("since"); raw != "" {
		var err error
		since, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || since < 0 {
			writeJSONError(w, 400, "invalid since")
			return
		}
	}
	writeJSON(w, 200, s.watchdog.snapshot(since, true, !s.mutations))
}
func (s *server) alertsMuteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "POST only")
		return
	}
	if !s.mutations {
		writeJSONError(w, 403, "read-only mode: LABOPS_MUTATIONS is not enabled")
		return
	}
	if s.st == nil || s.watchdog == nil {
		writeJSONError(w, 503, "watchdog store unavailable")
		return
	}
	if s.watchdog.initializationPending() {
		writeJSONError(w, 503, "watchdog policy migration is still initializing")
		return
	}
	var body struct {
		Minutes *int `json:"minutes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Minutes == nil || *body.Minutes < 0 || *body.Minutes > 43200 {
		writeJSONError(w, 400, "minutes must be between 0 and 43200")
		return
	}
	// Share the same lock and durable transaction with all policy editors.
	s.watchdogControlMu.Lock()
	defer s.watchdogControlMu.Unlock()
	raw, version, _, err := s.st.Load(r.Context(), "watchdog")
	if err != nil {
		writeJSONError(w, 503, "policy read failed")
		return
	}
	p, _, err := alarm.Migrate(raw)
	if err != nil {
		writeJSONError(w, 503, "stored policy invalid")
		return
	}
	before := p.MutedUntil
	p.MutedUntil = 0
	if *body.Minutes > 0 {
		p.MutedUntil = time.Now().Unix() + int64(*body.Minutes)*60
	}
	payload, _ := json.Marshal(p)
	entries := []audit.Entry{{Field: "muted_until", Before: mustRaw(before), After: mustRaw(p.MutedUntil)}}
	if err := s.st.SaveWithAudit(r.Context(), "watchdog", payload, version+1, actorOf(r), r.Header.Get("X-Audit-Reason"), entries); err != nil {
		writeJSONError(w, 503, "mute commit failed")
		return
	}
	s.watchdog.setPolicy(p, version+1, db.SourceRedis)
	writeJSON(w, 200, map[string]any{"muted_until": p.MutedUntil, "applied": true})
}
func (s *server) alertsTestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "POST only")
		return
	}
	if !s.mutations {
		writeJSONError(w, 403, "read-only mode: LABOPS_MUTATIONS is not enabled")
		return
	}
	if s.watchdog == nil || s.st == nil {
		writeJSONError(w, 503, "watchdog store unavailable")
		return
	}
	reason := "Operator requested a Watchdog test alert"
	if r.ContentLength != 0 {
		var body struct {
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeJSONError(w, 400, "invalid JSON")
			return
		}
		if body.Reason != "" {
			reason = strings.TrimSpace(body.Reason)
		}
	}
	if !validReason(reason) {
		writeJSONError(w, 400, "test reason must contain at least 4 characters")
		return
	}
	if err := s.st.AuditOnly(r.Context(), actorOf(r), "watchdog", reason, []audit.Entry{{Field: "test_alert", Before: mustRaw(nil), After: mustRaw("critical")}}); err != nil {
		writeJSONError(w, 503, "test audit failed")
		return
	}
	s.watchdog.mu.Lock()
	event := s.watchdog.appendAlert(time.Now().Unix(), "test", "test", "watchdog", "critical", "Watchdog test alert", "Operator requested a delivery test")
	s.watchdog.mu.Unlock()
	writeJSON(w, 200, map[string]any{"alert": event, "message": "Test event created; delivery respects saved routing and mute policy"})
}
