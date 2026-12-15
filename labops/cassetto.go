package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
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

type cassettoRun struct {
	Started  time.Time  `json:"started_at"`
	Ended    *time.Time `json:"ended_at"`
	Finished *time.Time `json:"finished_at"`
	Status   string     `json:"status"`
	Items    *int64     `json:"items_count"`
	Size     *int64     `json:"size_bytes"`
	Error    string     `json:"error_message"`
}

type verification struct {
	Status     string     `json:"status"`
	Checked    *int64     `json:"checked_items"`
	Bytes      *int64     `json:"checked_bytes"`
	Matched    *int64     `json:"matched_items,omitempty"`
	Missing    *int64     `json:"missing_items"`
	Corrupt    *int64     `json:"corrupt_items"`
	Zero       *int64     `json:"zero_byte_items,omitempty"`
	Duration   *int64     `json:"duration_ms,omitempty"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
}

// Explicit allowlist. Never relay remote responses or diagnostic strings verbatim.
type cassettoStatus struct {
	recentRuns      []cassettoRun
	VerifyAt        *time.Time     `json:"last_verify_at"`
	VerifyStatus    string         `json:"last_verify_status"`
	VerifySummary   *verification  `json:"last_verify_summary"`
	Verifying       bool           `json:"verify_running"`
	HasSavedRemote  bool           `json:"has_saved_remote"`
	BackupAvailable bool           `json:"backup_remote_available"`
	BackupType      string         `json:"backup_remote_type"`
	Reachable       bool           `json:"reachable"`
	Connected       bool           `json:"cloud_connected"`
	Policy          cassettoPolicy `json:"policy"`
	Staged          int64          `json:"staged"`
	Errors          int64          `json:"errors"`
	Syncing         int64          `json:"syncing"`
	Queued          int64          `json:"queued"`
	StagedBytes     int64          `json:"staged_bytes"`
	HotBytes        int64          `json:"hot_bytes"`
	Total           int64          `json:"pvc_total_bytes"`
	Free            *int64         `json:"pvc_free_bytes"`
	Usage           *float64       `json:"pvc_used_pct"`
	Oldest          *time.Time     `json:"oldest_staged_at"`
	Started         *time.Time     `json:"last_sync_started_at"`
	Finished        *time.Time     `json:"last_sync_finished_at"`
	Result          string         `json:"last_sync_status"`
	Error           string         `json:"last_sync_error"`
}

type cassettoConfig struct {
	HasSavedRemote bool `json:"has_saved_remote"`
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
	client := *c.http
	if path == "verify" {
		client.Timeout = 10 * time.Minute
	}
	res, err := client.Do(req)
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
	var response struct {
		cassettoStatus
		Runs []cassettoRun `json:"recent_runs"`
	}
	var cfg cassettoConfig
	if c.call(ctx, "GET", "status", nil, &response) != 200 || c.call(ctx, "GET", "config", nil, &cfg) != 200 || !cfg.valid() {
		return cassettoStatus{}
	}
	st := response.cassettoStatus
	st.recentRuns = response.Runs
	st.Reachable = true
	st.HasSavedRemote = st.HasSavedRemote && cfg.HasSavedRemote
	st.BackupAvailable, st.BackupType = false, ""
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

const vaultFolder = "dimora-cassetto"

type sharedRemote struct {
	base                     map[string]string
	kind, backupPath, bucket string
}

func (s *server) sharedRemote(ctx context.Context) sharedRemote {
	k, ok := s.api.(*kubeClient)
	if !ok {
		return sharedRemote{}
	}
	doc, err := k.backupCredentials(ctx)
	if err != nil || doc == nil {
		return sharedRemote{}
	}
	return backupBase(string(doc.Data["rclone.conf"]))
}

func backupBase(config string) sharedRemote {
	sections := cloudSections(config)
	name, path := "primary-base", ""
	if crypt := sections["primary-crypt"]; crypt != nil {
		if crypt["type"] != "crypt" {
			return sharedRemote{}
		}
		name, path, _ = strings.Cut(crypt["remote"], ":")
	}
	base := sections[name]
	r := sharedRemote{base: base, kind: base["type"], backupPath: strings.Trim(path, "/")}
	switch r.kind {
	case "crypt", "":
		return sharedRemote{}
	case "drive":
		if base["token"] == "" {
			return sharedRemote{}
		}
		r.kind = "google_drive"
	case "s3", "b2":
		bucket, prefix, ok := strings.Cut(r.backupPath, "/")
		if !ok || bucket == "" || prefix == "" {
			return sharedRemote{}
		}
		r.bucket, r.backupPath = bucket+"/", prefix
	}
	return r
}

func (r sharedRemote) vaultConfig(folder string) (string, error) {
	if folder == "" {
		folder = vaultFolder
	}
	// Keep the vault outside the backup tree, including on case-insensitive providers.
	path, backup := strings.ToLower(folder)+"/", strings.ToLower(r.backupPath)+"/"
	if r.base == nil || len(folder) > 255 || !folderPattern.MatchString(folder) || strings.TrimSpace(folder) != folder ||
		strings.Contains(folder, " /") || strings.HasPrefix(path, backup) || strings.HasPrefix(backup, path) {
		return "", errInvalidBackup
	}
	var b strings.Builder
	b.WriteString("[primary-base]\n")
	for _, key := range slices.Sorted(maps.Keys(r.base)) {
		fmt.Fprintf(&b, "%s = %s\n", key, r.base[key])
	}
	return b.String() + cryptSection("cassetto-crypt", "primary-base:"+r.bucket+folder), nil
}

func (req credentialRequest) vaultConfig(ctx context.Context, client *http.Client, verifier string) (string, error) {
	if !req.selectMode() || req.Password != "" || req.Init || req.Replace != "" || req.Reason != "" {
		return "", errInvalidBackup
	}
	config, remote, err := req.rcloneConfig(ctx, client, verifier, vaultFolder, "cassetto-crypt")
	if err != nil {
		return "", err
	}
	if req.Mode == "custom_rclone" {
		if req.Remote == "" || strings.Contains(strings.ToLower(config), "[cassetto-crypt]") {
			return "", errInvalidBackup
		}
		if strings.HasSuffix(remote, ":") {
			remote += vaultFolder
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
		st := s.cassetto.status(ctx)
		st.Verifying = s.verifying.Load() || st.VerifyStatus == "running"
		remote := s.sharedRemote(ctx)
		st.BackupAvailable, st.BackupType = remote.base != nil, remote.kind
		writeJSON(w, 200, st)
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
	if s.verifying.Load() {
		writeJSONError(w, 409, "Cloud verification in progress")
		return
	}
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
	case "verify":
		if !cfg.Connected {
			writeJSONError(w, 409, "connect cloud storage first")
			return
		}
		if r.ContentLength != 0 && !strictBody(r, &struct{}{}) {
			writeJSONError(w, 400, "invalid verification request")
			return
		}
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
		if a.Action == "evict_hot_cache" {
			a.Action = "evict_cache"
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
			if !cfg.HasSavedRemote {
				writeJSONError(w, 409, "no saved cloud connection")
				return
			}
			entry.Field = "resume"
			body = map[string]bool{"cloud_connected": true}
		}
	}
	// Record intent before OAuth exchange or any external change. No provider fields enter the audit log.
	if s.st == nil || s.st.auditOnly(ctx, actor, "cassetto", "Cassetto operation requested", []auditEntry{entry}) != nil {
		writeJSONError(w, 503, "audit unavailable")
		return
	}
	if field == "verify" {
		if s.backups == nil || s.startVerification(ctx) != nil {
			writeJSONError(w, 503, "Cloud verification ledger unavailable")
			return
		}
		writeJSON(w, 202, map[string]bool{"ok": true, "queued": true})
		return
	}
	var config string
	if field == "connect" && body == nil {
		var err error
		if credentials.Mode == "inherit_backup" {
			if credentials != (credentialRequest{Mode: "inherit_backup", Folder: credentials.Folder}) {
				writeJSONError(w, 400, "unexpected shared remote settings")
				return
			}
			remote := s.sharedRemote(ctx)
			if remote.base == nil {
				writeJSONError(w, 409, "shared backup remote unavailable")
				return
			}
			config, err = remote.vaultConfig(credentials.Folder)
			if err != nil {
				writeJSONError(w, 400, "choose a valid folder outside the backup path")
				return
			}
		} else {
			var verifier string
			if cookie, err := r.Cookie(verifierCookie); err == nil {
				verifier = cookie.Value
			}
			config, err = credentials.vaultConfig(ctx, s.http, verifier)
			if err != nil {
				writeJSONError(w, 400, "check provider settings or restart Google sign-in")
				return
			}
		}
		if credentials.Mode == "google_drive" {
			http.SetCookie(w, &http.Cookie{Name: verifierCookie, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		}
		body = map[string]string{"rclone_conf": config}
	}
	var code int
	if method == "POST" && s.backups != nil {
		code = s.runCassettoAction(ctx, entry.Field, body)
	} else {
		code = s.cassetto.call(ctx, method, path, body, nil)
	}
	switch code {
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
