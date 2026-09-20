package main

// Signal-specific operator APIs.
//
// Phone numbers are required by signal-cli and by the bot's authorization
// check, but they are never returned to the browser or written to audit_log.
// LabOps exposes stable opaque row IDs and masked labels, and resolves IDs to
// plaintext only inside the trusted process immediately before a Secret write.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const allowedSendersKey = "allowed-senders.json"

var signalNumberRE = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

type allowedSender struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Number  string `json:"number"`
	Enabled bool   `json:"enabled"`
}

type allowedSendersDocument struct {
	Version int             `json:"version"`
	Senders []allowedSender `json:"senders"`
}

type senderView struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Masked  string `json:"masked"`
	Enabled bool   `json:"enabled"`
}

type senderMutation struct {
	Number  string `json:"number"`
	Label   string `json:"label"`
	Enabled *bool  `json:"enabled,omitempty"`
	Reason  string `json:"reason"`
}

func decodeJSON(r *http.Request, out any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func normalizeSignalNumber(raw string) string {
	n := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(raw))
	if !strings.HasPrefix(n, "+") && n != "" {
		n = "+" + n
	}
	if !signalNumberRE.MatchString(n) {
		return ""
	}
	return n
}

func maskSignalNumber(number string) string {
	if len(number) <= 5 {
		return "••••"
	}
	return number[:min(4, len(number)-4)] + " •••• " + number[len(number)-4:]
}

func senderViews(doc allowedSendersDocument) []senderView {
	out := make([]senderView, 0, len(doc.Senders))
	for _, row := range doc.Senders {
		out = append(out, senderView{ID: row.ID, Label: row.Label, Masked: maskSignalNumber(row.Number), Enabled: row.Enabled})
	}
	return out
}

func senderID() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func parseAllowedSenders(data map[string][]byte) (allowedSendersDocument, error) {
	doc := allowedSendersDocument{Version: 1, Senders: []allowedSender{}}
	if raw := data[allowedSendersKey]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return doc, fmt.Errorf("decode structured allowlist: %w", err)
		}
		if doc.Version != 1 {
			return doc, fmt.Errorf("unsupported allowlist version %d", doc.Version)
		}
	}
	// Transparently import the legacy CSV on the first structured edit.
	existing := map[string]bool{}
	for _, row := range doc.Senders {
		existing[row.Number] = true
	}
	for _, raw := range regexp.MustCompile(`[,;\n]`).Split(string(data["allowed-numbers"]), -1) {
		number := normalizeSignalNumber(raw)
		if number == "" || existing[number] {
			continue
		}
		id, err := senderID()
		if err != nil {
			return doc, err
		}
		doc.Senders = append(doc.Senders, allowedSender{ID: id, Label: "Imported sender", Number: number, Enabled: true})
		existing[number] = true
	}
	for _, row := range doc.Senders {
		if row.ID == "" || normalizeSignalNumber(row.Number) == "" {
			return doc, fmt.Errorf("stored allowlist contains an invalid row")
		}
	}
	return doc, nil
}

func encodeAllowedSenders(current map[string][]byte, doc allowedSendersDocument) (map[string][]byte, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	next := make(map[string][]byte, len(current)+1)
	for key, value := range current {
		next[key] = value
	}
	next[allowedSendersKey] = raw
	// One source of truth after the first structured write.
	next["allowed-numbers"] = []byte("")
	return next, nil
}

func validReason(reason string) bool { return len(strings.TrimSpace(reason)) >= 8 }

func (s *server) requireSignalMutation(w http.ResponseWriter, reason string) bool {
	if !s.mutations {
		writeJSONError(w, http.StatusForbidden, "read-only mode: mutations are disabled")
		return false
	}
	if s.writer == nil || s.st == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Signal operator storage is unavailable")
		return false
	}
	if !validReason(reason) {
		writeJSONError(w, http.StatusBadRequest, "a change reason of at least 8 characters is required")
		return false
	}
	return true
}

func (s *server) readAllowedSenders(ctx context.Context) (allowedSendersDocument, map[string][]byte, string, error) {
	data, rv, err := s.writer.GetSecret(ctx, "integrations", "signal-bot-runtime")
	if err != nil {
		return allowedSendersDocument{}, nil, "", err
	}
	doc, err := parseAllowedSenders(data)
	return doc, data, rv, err
}

func (s *server) writeAllowedSenders(ctx context.Context, doc allowedSendersDocument, current map[string][]byte, rv string) error {
	next, err := encodeAllowedSenders(current, doc)
	if err != nil {
		return err
	}
	return s.writer.UpdateSecretVersion(ctx, "integrations", "signal-bot-runtime", next, rv)
}

func (s *server) signalSendersHandler(w http.ResponseWriter, r *http.Request) {
	if s.writer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Signal operator storage is unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		doc, _, _, err := s.readAllowedSenders(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, safeError(err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": senderViews(doc), "readOnly": !s.mutations})
	case http.MethodPost:
		var body senderMutation
		if err := decodeJSON(r, &body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !s.requireSignalMutation(w, body.Reason) {
			return
		}
		number := normalizeSignalNumber(body.Number)
		label := strings.TrimSpace(body.Label)
		if number == "" || len(label) < 1 || len(label) > 80 {
			writeJSONError(w, http.StatusBadRequest, "a valid E.164 number and a label of 1 to 80 characters are required")
			return
		}
		doc, current, rv, err := s.readAllowedSenders(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, safeError(err))
			return
		}
		for _, row := range doc.Senders {
			if row.Number == number {
				writeJSONError(w, http.StatusConflict, "that sender is already authorized")
				return
			}
		}
		id, err := senderID()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not generate sender identifier")
			return
		}
		row := allowedSender{ID: id, Label: label, Number: number, Enabled: true}
		doc.Senders = append(doc.Senders, row)
		if err := s.writeAllowedSenders(r.Context(), doc, current, rv); err != nil {
			writeJSONError(w, http.StatusConflict, "allowlist changed concurrently; refresh and retry")
			return
		}
		_ = s.auditSecretChange(r.Context(), "signal.allowed-senders", s.operator(), strings.TrimSpace(body.Reason), auditEntry{Field: "sender." + id, Before: mustRaw(nil), After: mustRaw(senderView{ID: id, Label: label, Masked: maskSignalNumber(number), Enabled: true})})
		writeJSON(w, http.StatusCreated, map[string]any{"applied": true, "item": senderViews(allowedSendersDocument{Senders: []allowedSender{row}})[0], "message": "Sender authorized; the bot will observe it on its next live refresh."})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *server) signalSenderHandler(w http.ResponseWriter, r *http.Request) {
	var body senderMutation
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.requireSignalMutation(w, body.Reason) {
		return
	}
	id := r.PathValue("id")
	doc, current, rv, err := s.readAllowedSenders(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, safeError(err))
		return
	}
	index := -1
	for i := range doc.Senders {
		if doc.Senders[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		writeJSONError(w, http.StatusNotFound, "sender not found")
		return
	}
	before := senderViews(allowedSendersDocument{Senders: []allowedSender{doc.Senders[index]}})[0]
	switch r.Method {
	case http.MethodPut:
		label := strings.TrimSpace(body.Label)
		if label == "" || len(label) > 80 || body.Enabled == nil {
			writeJSONError(w, http.StatusBadRequest, "label and enabled are required")
			return
		}
		doc.Senders[index].Label = label
		doc.Senders[index].Enabled = *body.Enabled
	case http.MethodDelete:
		doc.Senders = append(doc.Senders[:index], doc.Senders[index+1:]...)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.writeAllowedSenders(r.Context(), doc, current, rv); err != nil {
		writeJSONError(w, http.StatusConflict, "allowlist changed concurrently; refresh and retry")
		return
	}
	after := any(nil)
	if r.Method == http.MethodPut {
		after = senderViews(allowedSendersDocument{Senders: []allowedSender{doc.Senders[index]}})[0]
	}
	_ = s.auditSecretChange(r.Context(), "signal.allowed-senders", s.operator(), strings.TrimSpace(body.Reason), auditEntry{Field: "sender." + id, Before: mustRaw(before), After: mustRaw(after)})
	writeJSON(w, http.StatusOK, map[string]any{"applied": true, "message": "Allowlist updated; the bot will observe it on its next live refresh."})
}

type signalAccountView struct {
	ID     string `json:"id"`
	Masked string `json:"masked"`
	Active bool   `json:"active"`
}

func accountID(number string) string { return checksumOf([]byte("signal-account:" + number)) }

func (s *server) httpClient() *http.Client {
	if s.http != nil {
		return s.http
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (s *server) signalAccounts(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.signalURL+"/v1/accounts", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Signal API accounts returned HTTP %d", resp.StatusCode)
	}
	var accounts []string
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&accounts); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(accounts))
	for _, raw := range accounts {
		if n := normalizeSignalNumber(raw); n != "" {
			out = append(out, n)
		}
	}
	return out, nil
}

func (s *server) activeSignalAccount(ctx context.Context) (string, error) {
	data, _, err := s.writer.GetSecret(ctx, "integrations", "signal-bot-runtime")
	if err != nil {
		return "", err
	}
	return normalizeSignalNumber(string(data["signal-account"])), nil
}

func (s *server) signalAccountHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	accounts, err := s.signalAccounts(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, safeError(err))
		return
	}
	active, err := s.activeSignalAccount(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, safeError(err))
		return
	}
	views := make([]signalAccountView, 0, len(accounts))
	for _, account := range accounts {
		views = append(views, signalAccountView{ID: accountID(account), Masked: maskSignalNumber(account), Active: account == active})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": views, "readOnly": !s.mutations})
}

func (s *server) signalAccountLinkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.mutations {
		writeJSONError(w, http.StatusForbidden, "read-only mode: mutations are disabled")
		return
	}
	endpoint := s.signalURL + "/v1/qrcodelink?device_name=" + url.QueryEscape("LabOps Signal Bot")
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil)
	resp, err := s.httpClient().Do(req)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, safeError(err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("Signal link endpoint returned HTTP %d", resp.StatusCode))
		return
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 2<<20))
}

func (s *server) signalAccountActivateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		AccountID string `json:"accountId"`
		Reason    string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.requireSignalMutation(w, body.Reason) {
		return
	}
	accounts, err := s.signalAccounts(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, safeError(err))
		return
	}
	selected := ""
	for _, account := range accounts {
		if accountID(account) == body.AccountID {
			selected = account
			break
		}
	}
	if selected == "" {
		writeJSONError(w, http.StatusBadRequest, "the selected account is not linked in Signal API")
		return
	}
	data, rv, err := s.writer.GetSecret(r.Context(), "integrations", "signal-bot-runtime")
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, safeError(err))
		return
	}
	before := normalizeSignalNumber(string(data["signal-account"]))
	next := make(map[string][]byte, len(data))
	for key, value := range data {
		next[key] = value
	}
	next["signal-account"] = []byte(selected)
	if err := s.writer.UpdateSecretVersion(r.Context(), "integrations", "signal-bot-runtime", next, rv); err != nil {
		writeJSONError(w, http.StatusConflict, "Signal account changed concurrently; refresh and retry")
		return
	}
	_ = s.auditSecretChange(r.Context(), "signal.account", s.operator(), strings.TrimSpace(body.Reason), auditEntry{Field: "active-account", Before: mustRaw(maskSignalNumber(before)), After: mustRaw(maskSignalNumber(selected))})
	writeJSON(w, http.StatusOK, map[string]any{"applied": true, "message": "Account activated; the bot will reconnect its Signal transport on the next live refresh."})
}
