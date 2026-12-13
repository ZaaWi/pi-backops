package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type cassettoPolicy struct {
	Enabled bool   `json:"sync_enabled"`
	Zone    string `json:"timezone"`
	Start   string `json:"window_start"`
	End     string `json:"window_end"`
	Rate    int    `json:"bwlimit_kbps"`
	Cap     int64  `json:"hot_cache_cap_gb"`
}

func (p cassettoPolicy) valid() bool {
	_, zoneErr := time.LoadLocation(p.Zone)
	_, startErr := time.Parse("15:04", p.Start)
	_, endErr := time.Parse("15:04", p.End)
	return p.Zone != "" && zoneErr == nil && len(p.Start) == 5 && len(p.End) == 5 && startErr == nil && endErr == nil && p.Start != p.End && p.Rate >= 1 && p.Rate <= 1000000 && p.Cap >= 0 && p.Cap <= 40
}

// Explicit allowlist. Never relay remote responses or diagnostic strings verbatim.
type cassettoStatus struct {
	Reachable   bool           `json:"reachable"`
	Connected   bool           `json:"cloud_connected"`
	Policy      cassettoPolicy `json:"policy"`
	Staged      int64          `json:"staged"`
	Errors      int64          `json:"errors"`
	Syncing     int64          `json:"syncing"`
	Queued      int64          `json:"queued"`
	StagedBytes int64          `json:"staged_bytes"`
	HotBytes    int64          `json:"hot_bytes"`
	Total       int64          `json:"pvc_total_bytes"`
	Free        *int64         `json:"pvc_free_bytes"`
	Usage       *float64       `json:"pvc_used_pct"`
	Oldest      *time.Time     `json:"oldest_staged_at"`
	Started     *time.Time     `json:"last_sync_started_at"`
	Finished    *time.Time     `json:"last_sync_finished_at"`
	Result      string         `json:"last_sync_status"`
	Error       string         `json:"last_sync_error"`
}

type cassettoConfig struct {
	cassettoPolicy
	Connected bool `json:"cloud_connected"`
}

type cassettoClient struct {
	base, token string
	http        *http.Client
}

func newCassettoClient() *cassettoClient {
	return &cassettoClient{
		base:  strings.TrimRight(env("DIMORA_OPS_URL", "http://home-keep.dimora.svc.cluster.local:8080"), "/") + "/api/internal/cassetto/",
		token: os.Getenv("CASSETTO_OPS_TOKEN"),
		http:  &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (c *cassettoClient) call(ctx context.Context, method, path string, body, out any) int {
	if c == nil || c.token == "" {
		return 503
	}
	var buf bytes.Buffer
	if body != nil && (json.NewEncoder(&buf).Encode(body) != nil || buf.Len() > 32<<10) {
		return 400
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, &buf)
	if err != nil {
		return 503
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return 503
	}
	defer res.Body.Close()
	if res.StatusCode == 200 && out != nil && json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(out) != nil {
		return 502
	}
	return res.StatusCode
}

func (c *cassettoClient) status(ctx context.Context) cassettoStatus {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var st cassettoStatus
	var cfg cassettoConfig
	if c.call(ctx, "GET", "status", nil, &st) != 200 || c.call(ctx, "GET", "config", nil, &cfg) != 200 || !cfg.valid() {
		return cassettoStatus{}
	}
	st.Reachable = true
	st.Connected = st.Connected && cfg.Connected
	st.Policy = cfg.cassettoPolicy
	st.Queued = st.Staged + st.Errors
	st.Usage = nil
	if st.Total > 0 && st.Free != nil && *st.Free <= st.Total {
		st.Usage = valuePtr(100 * float64(st.Total-*st.Free) / float64(st.Total))
	}
	st.Error = ""
	switch st.Result {
	case "idle", "running", "paused", "ok":
	case "error":
		st.Error = "Cloud transfer or verification failed"
	default:
		st.Result = "unknown"
	}
	return st
}

func (req credentialRequest) vaultConfig(ctx context.Context, client *http.Client, verifier string) (string, error) {
	const folder = "dimora-cassetto"
	if !req.selectMode() || req.Password != "" || req.Init || req.Replace != "" || req.Reason != "" {
		return "", errInvalidBackup
	}
	config, remote, err := req.rcloneConfig(ctx, client, verifier, folder, "cassetto-crypt")
	if err != nil {
		return "", err
	}
	if req.Mode == "custom_rclone" {
		if req.Remote == "" || strings.Contains(strings.ToLower(config), "[cassetto-crypt]") {
			return "", errInvalidBackup
		}
		if strings.HasSuffix(remote, ":") {
			remote += folder
		}
		config += cryptSection("cassetto-crypt", remote)
		if !validCustom(config, "cassetto-crypt:") {
			return "", errInvalidBackup
		}
	}
	return config, nil
}

const recoveryInstructions = `# Cassetto recovery — keep this file private in a password manager.
# Save as rclone.conf with owner-only permissions. It contains cloud access and both crypt keys.
# Verify with: rclone --config ./rclone.conf lsd cassetto-crypt:
# Recover to an empty local directory: rclone --config ./rclone.conf copy cassetto-crypt: ./recovered
# Retain the Dimora database and local volume backups for metadata and unsynced originals.
# Restore this exact config through Dimora ops after session key rotation. Never regenerate keys for an existing vault.
`

func (s *server) cassettoHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor := strings.TrimSpace(r.Header.Get("X-LabOps-User"))
	if actor == "" {
		writeJSONError(w, 401, "operator authentication required")
		return
	}
	ctx := r.Context()
	if r.Method == "GET" || r.Method == "HEAD" {
		writeJSON(w, 200, s.cassetto.status(ctx))
		return
	}
	if !s.mutations || os.Getenv("LABOPS_MUTATIONS") != "1" {
		writeJSONError(w, 403, "mutations disabled")
		return
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if (r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https") || (site != "" && site != "same-origin") || strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]) != "application/json" {
		writeJSONError(w, 403, "same-origin HTTPS JSON required")
		return
	}
	if !s.cassettoMu.TryLock() {
		writeJSONError(w, 409, "another Cassetto operation is in progress")
		return
	}
	defer s.cassettoMu.Unlock()
	var cfg cassettoConfig
	if s.cassetto.call(ctx, "GET", "config", nil, &cfg) != 200 || !cfg.valid() {
		writeJSONError(w, 503, "Cassetto unavailable")
		return
	}
	field := strings.TrimPrefix(r.URL.Path, "/api/cassetto/")
	entry := auditEntry{Field: field, After: mustRaw("requested")}
	method, path := "PUT", "config"
	var body any
	var credentials credentialRequest
	switch field {
	case "policy":
		before := cfg.cassettoPolicy
		policy := &cfg.cassettoPolicy
		if !strictBody(r, &policy) || policy == nil || !policy.valid() {
			writeJSONError(w, 400, "invalid storage or sync policy")
			return
		}
		entry.Before, entry.After = mustRaw(before), mustRaw(policy)
		body = policy
	case "actions":
		var a struct {
			Action string `json:"action"`
		}
		if !strictBody(r, &a) {
			writeJSONError(w, 400, "invalid action")
			return
		}
		switch a.Action {
		case "disconnect":
			body = map[string]bool{"cloud_connected": false}
		case "test_remote", "sync_now", "evict_cache":
			method, path, body = "POST", "actions", a
		default:
			writeJSONError(w, 400, "unknown action")
			return
		}
		if !cfg.Connected {
			writeJSONError(w, 409, "connect cloud storage first")
			return
		}
		entry.Field = a.Action
	case "connect":
		if cfg.Connected {
			writeJSONError(w, 409, "cloud storage is already connected")
			return
		}
		if !strictBody(r, &credentials) {
			writeJSONError(w, 400, "invalid cloud setup")
			return
		}
		if credentials == (credentialRequest{Mode: "resume"}) {
			entry.Field = "resume"
			body = map[string]bool{"cloud_connected": true}
		}
	}
	// Record intent before OAuth exchange or any external change. No provider fields enter the audit log.
	if s.st == nil || s.st.auditOnly(ctx, actor, "cassetto", "Cassetto operation requested", []auditEntry{entry}) != nil {
		writeJSONError(w, 503, "audit unavailable")
		return
	}
	var config string
	if field == "connect" && body == nil {
		var verifier string
		if cookie, err := r.Cookie(verifierCookie); err == nil {
			verifier = cookie.Value
		}
		var err error
		config, err = credentials.vaultConfig(ctx, s.http, verifier)
		if err != nil {
			writeJSONError(w, 400, "check provider settings or restart Google sign-in")
			return
		}
		if credentials.Mode == "google_drive" {
			http.SetCookie(w, &http.Cookie{Name: verifierCookie, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		}
		body = map[string]string{"rclone_conf": config}
	}
	switch code := s.cassetto.call(ctx, method, path, body, nil); code {
	case 200, 202:
		if config != "" {
			writeJSON(w, 200, map[string]string{"recovery_bundle": recoveryInstructions + config})
			return
		}
		writeJSON(w, code, map[string]bool{"ok": true, "queued": code == 202})
	case 400:
		writeJSONError(w, 400, "check storage policy, remote configuration or saved connection")
	case 409:
		writeJSONError(w, 409, "Cassetto is busy")
	default:
		writeJSONError(w, 502, fmt.Sprintf("Cassetto %s failed or unavailable", entry.Field))
	}
}
