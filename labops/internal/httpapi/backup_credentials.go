package httpapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"labops/internal/audit"
	"labops/internal/backups"
	"labops/internal/connectors"
	"labops/internal/k8s"

	"github.com/jackc/pgx/v5/pgxpool"
)

func (s *server) credentialHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	actor := strings.TrimSpace(r.Header.Get("X-LabOps-User"))
	if actor == "" {
		writeJSONError(w, 401, "operator authentication required")
		return
	}
	if !s.mutations {
		writeJSONError(w, 403, "mutations disabled")
		return
	}
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		writeJSONError(w, 403, "HTTPS required")
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		writeJSONError(w, 403, "same origin required")
		return
	}
	var req connectors.Credentials
	connect := r.URL.Path == "/api/backups/credentials/connect"
	if r.Method == "GET" {
		req.Reason = r.Header.Get("X-Audit-Reason")
		if r.URL.Path == "/api/backups/oauth/google/url" {
			req.ClientID = r.URL.Query().Get("client_id")
			req.Mode = "google_drive"
			req.ClientSecret = r.Header.Get("X-OAuth-Client-Secret")
			if r.URL.Query().Has("client_secret") {
				writeJSONError(w, 400, "invalid client parameters")
				return
			}
		}
	} else if r.Method == "POST" && strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]) == "application/json" {
		if !strictBody(r, &req) || connect && !req.SelectMode() || !connect && req != (connectors.Credentials{Reason: req.Reason}) {
			writeJSONError(w, 400, "invalid credential request")
			return
		}
	} else {
		writeJSONError(w, 400, "expected JSON")
		return
	}
	if req.Mode == "google_drive" && !req.ValidDriveClient() {
		writeJSONError(w, 400, "Enter a valid Google Desktop Client ID and Client Secret from your own Google Cloud project.")
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if r.Method == "POST" && !req.AuditSafe() {
		writeJSONError(w, 400, "provide an audit reason of at least 4 characters without credentials")
		return
	}
	k, ok := s.api.(*k8s.Client)
	if !ok || s.backups == nil {
		writeJSONError(w, 503, "credential service unavailable")
		return
	}
	ctx := r.Context()
	if r.URL.Path == "/api/backups/oauth/google/url" {
		verifier := rand.Text() + rand.Text()
		http.SetCookie(w, &http.Cookie{Name: connectors.VerifierCookie, Value: verifier, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: 600})
		writeJSON(w, 200, map[string]string{"url": connectors.DriveURL(req.ClientID, verifier)})
		return
	}
	if r.Method == "GET" {
		doc, err := k.BackupCredentials(ctx)
		if err != nil {
			writeJSONError(w, 503, "credential status unavailable")
			return
		}
		writeJSON(w, 200, connectors.StatusOf(doc))
		return
	}
	var verifier string
	if req.Mode == "google_drive" {
		if cookie, e := r.Cookie(connectors.VerifierCookie); e == nil {
			verifier = cookie.Value
		}
	}
	c, err := s.backups.Acquire(ctx)
	if err != nil {
		writeJSONError(w, 503, "backup database unavailable")
		return
	}
	defer c.Release()
	result, err := saveCredentials(req, ctx, c, k, s.http, verifier, actor, r.URL.Path)
	if verifier != "" && (err == nil || errors.Is(err, connectors.ErrGoogle)) {
		http.SetCookie(w, &http.Cookie{Name: connectors.VerifierCookie, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	}
	switch {
	case errors.Is(err, backups.ErrBusy):
		writeJSONError(w, 409, backups.ErrBusy.Error())
	case errors.Is(err, backups.ErrInvalid):
		writeJSONError(w, 400, "invalid credentials, remote or repository selection")
	case errors.Is(err, connectors.ErrGoogle):
		writeJSONError(w, 400, connectors.ErrGoogle.Error())
	case errors.Is(err, errCredentialConflict):
		writeJSONError(w, 409, errCredentialConflict.Error())
	case err != nil:
		writeJSONError(w, 503, "credential operation failed")
	default:
		writeJSON(w, 200, result)
	}
}

var errCredentialConflict = errors.New("credentials changed or missing. Refresh status and review before continuing")

func saveCredentials(req connectors.Credentials, ctx context.Context, c *pgxpool.Conn, k *k8s.Client, client *http.Client, verifier, actor, path string) (map[string]any, error) {
	tx, err := c.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = backupLock(ctx, tx); err != nil {
		return nil, err
	}
	doc, err := k.BackupCredentials(ctx)
	if err != nil {
		return nil, err
	}
	status := connectors.StatusOf(doc)
	policy, err := backups.LoadSettings(ctx, tx)
	if err != nil {
		return nil, err
	}
	result := map[string]any{}
	var data map[string][]byte
	var remote, rv string
	if req.Mode != "" {
		if req.Replace != status.Checksum {
			return nil, errCredentialConflict
		}
		if doc != nil {
			rv = doc.Metadata.ResourceVersion
		}
		if req.Mode == "google_drive" && status.RemoteType == "google_drive" {
			if err = tx.QueryRow(ctx, "SELECT rclone_remote FROM backup_remotes WHERE name=$1", policy.Remote).Scan(&remote); err != nil {
				return nil, err
			}
			data, err = req.RefreshDrive(ctx, client, verifier, doc, remote)
		} else {
			data, remote, err = req.Build(ctx, client, verifier)
		}
		if err != nil {
			return nil, err
		}
		// Do not redirect an existing snapshot catalog to a different remote.
		tag, err := tx.Exec(ctx, `UPDATE backup_remotes SET rclone_remote=$2,oauth_client_id=$3,last_tested_at=NULL,last_test_status=NULL
 WHERE name=$1 AND enabled AND (rclone_remote=$2 OR NOT EXISTS(SELECT FROM backup_runs WHERE remote_name=$1 AND status IN ('partial','succeeded','paused_delta')))
 AND NOT EXISTS(SELECT FROM backup_remotes WHERE name<>$1 AND rclone_remote=$2)`, policy.Remote, remote, req.ClientID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() != 1 {
			return nil, backups.ErrInvalid
		}
	} else if !status.HasPassword || !status.HasConfig {
		return nil, errCredentialConflict
	}
	if req.Init || req.Mode == "" {
		if _, err = tx.Exec(ctx, "INSERT INTO backup_tasks(job_name,probe,init_repo) VALUES($1,$2,true)", "probe-"+strings.ToLower(rand.Text()), policy.Remote); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, "UPDATE backup_remotes SET last_test_status='queued',last_tested_at=NULL WHERE name=$1", policy.Remote); err != nil {
			return nil, err
		}
		result["queued"] = true
	}
	if err = audit.Append(ctx, tx, actor, "backups", req.Reason, []audit.Entry{{Field: path, After: mustRaw(map[string]any{"mode": req.Mode, "queued": result["queued"]})}}); err != nil {
		return nil, err
	}
	if data != nil {
		if err = k.CreateOrUpdateSecret(ctx, req.Mode, rv, data["rclone.conf"], data["RESTIC_PASSWORD"]); err != nil {
			return nil, err
		}
		result["connected"] = true
		result["checksum"] = connectors.StatusOf(&k8s.BackupSecret{Data: data}).Checksum
		result["recovery_bundle"] = fmt.Sprintf("RESTIC_REPOSITORY=rclone:%s\nRESTIC_PASSWORD=%s\n\n--- rclone.conf ---\n%s", remote, data["RESTIC_PASSWORD"], data["rclone.conf"])
	}
	// An external Secret write cannot be rolled back by PostgreSQL. Preserve
	// the only recovery response even if the probe transaction fails to commit.
	if err = tx.Commit(ctx); err != nil {
		if data == nil {
			return nil, err
		}
		result["queued"] = false
		result["warning"] = "Credentials saved. Check the active remote and retry the repository test."
	}
	return result, nil
}
