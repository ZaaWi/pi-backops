package httpapi

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"labops/internal/audit"
	"labops/internal/backups"
	"labops/internal/cassetto"
	"labops/internal/connectors"
	"labops/internal/k8s"
)

type sharedRemote struct {
	base                     map[string]string
	kind, backupPath, bucket string
}

func (s *server) sharedRemote(ctx context.Context) sharedRemote {
	k, ok := s.api.(*k8s.Client)
	if !ok {
		return sharedRemote{}
	}
	doc, err := k.BackupCredentials(ctx)
	if err != nil || doc == nil {
		return sharedRemote{}
	}
	return backupBase(string(doc.Data["rclone.conf"]))
}

func backupBase(config string) sharedRemote {
	sections := connectors.CloudSections(config)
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
		folder = connectors.VaultFolder
	}
	// Keep the vault outside the backup tree, including on case-insensitive providers.
	path, backup := strings.ToLower(folder)+"/", strings.ToLower(r.backupPath)+"/"
	if r.base == nil || len(folder) > 255 || !connectors.FolderPattern.MatchString(folder) || strings.TrimSpace(folder) != folder ||
		strings.Contains(folder, " /") || strings.HasPrefix(path, backup) || strings.HasPrefix(backup, path) {
		return "", backups.ErrInvalid
	}
	var b strings.Builder
	b.WriteString("[primary-base]\n")
	for _, key := range slices.Sorted(maps.Keys(r.base)) {
		fmt.Fprintf(&b, "%s = %s\n", key, r.base[key])
	}
	return b.String() + connectors.CryptSection("cassetto-crypt", "primary-base:"+r.bucket+folder), nil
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
		st := s.cassetto.Status(ctx)
		st.Verifying = s.verifying.Load() || st.VerifyStatus == "running"
		remote := s.sharedRemote(ctx)
		st.BackupAvailable, st.BackupType = remote.base != nil, remote.kind
		writeJSON(w, 200, st)
		return
	}
	if !s.mutations {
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
	var cfg cassetto.Config
	if s.cassetto.Call(ctx, "GET", "config", nil, &cfg) != 200 || !cfg.Valid() {
		writeJSONError(w, 503, "Cassetto unavailable")
		return
	}
	field := strings.TrimPrefix(r.URL.Path, "/api/cassetto/")
	entry := audit.Entry{Field: field, After: mustRaw(map[string]bool{"requested": true})}
	method, path := "PUT", "config"
	var body any
	var credentials connectors.Credentials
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
		before := cfg.Policy
		policy := &cfg.Policy
		if !strictBody(r, &policy) || policy == nil || !policy.Valid() {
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
		if credentials == (connectors.Credentials{Mode: "resume"}) {
			if !cfg.HasSavedRemote {
				writeJSONError(w, 409, "no saved cloud connection")
				return
			}
			entry.Field = "resume"
			body = map[string]bool{"cloud_connected": true}
		}
	}
	var config string
	if field == "connect" && body == nil {
		var err error
		if credentials.Mode == "inherit_backup" {
			if credentials != (connectors.Credentials{Mode: "inherit_backup", Folder: credentials.Folder}) {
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
			if cookie, err := r.Cookie(connectors.VerifierCookie); err == nil {
				verifier = cookie.Value
			}
			config, err = credentials.VaultConfig(ctx, s.http, verifier)
			if err != nil {
				writeJSONError(w, 400, "check provider settings or restart Google sign-in")
				return
			}
		}
		if credentials.Mode == "google_drive" {
			http.SetCookie(w, &http.Cookie{Name: connectors.VerifierCookie, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		}
		body = map[string]string{"rclone_conf": config}
	}
	// Record intent before OAuth exchange or any external change. No provider fields enter the audit log.
	if s.st == nil || s.st.AuditOnly(ctx, actor, "cassetto", r.Header.Get("X-Audit-Reason"), []audit.Entry{entry}) != nil {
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
	var code int
	if method == "POST" && s.backups != nil {
		code = s.runCassettoAction(ctx, entry.Field, body)
	} else {
		code = s.cassetto.Call(ctx, method, path, body, nil)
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
