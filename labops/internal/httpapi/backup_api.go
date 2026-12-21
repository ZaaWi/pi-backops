package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"labops/internal/backups"
	"labops/internal/connectors"
	"labops/internal/k8s"
	alarm "labops/internal/watchdog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func backupRoutes(m *http.ServeMux, s *server) {
	for _, route := range []string{"GET /api/backups/credentials/status", "GET /api/backups/oauth/google/url", "POST /api/backups/credentials/connect", "POST /api/backups/credentials/test"} {
		m.HandleFunc(route, s.credentialHandler)
	}
	for _, route := range []string{"GET /api/backups/overview", "PUT /api/backups/settings", "PUT /api/backups/remotes/{name}", "POST /api/backups/remotes/{name}/test", "PUT /api/backups/targets/{id}", "POST /api/backups/run"} {
		m.HandleFunc(route, s.backupHandler)
	}
}

// Traefik replaces the identity header after BasicAuth. Only its listener
// accepts that header. The bot uses a separate, audience-bound projection.
func (s *server) backupHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor := r.Header.Get("X-LabOps-User")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if actor == "" && !(read && s.backupBot(ctx, r.Header.Get("Authorization"))) {
		writeJSONError(w, 401, "authentication required")
		return
	}
	locked := !s.mutations
	if !read && locked {
		writeJSONError(w, 403, "mutations disabled")
		return
	}
	if !read && (!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || r.Header.Get("Sec-Fetch-Site") == "cross-site") {
		writeJSONError(w, 400, "expected same-origin JSON")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.backups == nil {
		writeJSONError(w, 503, "backup database unavailable")
		return
	}
	c, err := s.backups.Acquire(ctx)
	if err != nil {
		writeJSONError(w, 503, "backup database unavailable")
		return
	}
	defer c.Release()
	if read {
		data, e := backups.Overview(ctx, c, locked)
		if e != nil {
			writeJSONError(w, 503, "backup overview unavailable")
			return
		}
		if k, ok := s.api.(*k8s.Client); ok && actor != "" {
			doc, err := k.BackupCredentials(ctx)
			if err == nil {
				status := connectors.StatusOf(doc)
				data["credentials"] = map[string]bool{"configured": status.HasConfig && status.HasPassword}
			}
		}
		writeJSON(w, 200, data)
		return
	}
	result, err := mutateBackup(ctx, c, r, actor)
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, backups.ErrBusy):
		writeJSONError(w, 409, err.Error())
	case errors.Is(err, backups.ErrInvalid) || errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "23") || strings.HasPrefix(pg.Code, "22")):
		writeJSONError(w, 400, backups.ErrInvalid.Error())
	case err != nil:
		writeJSONError(w, 503, "backup change failed")
	default:
		writeJSON(w, 200, map[string]string{"result": result})
	}
}

func (s *server) backupBot(ctx context.Context, auth string) bool {
	k, ok := s.api.(*k8s.Client)
	token, okToken := strings.CutPrefix(auth, "Bearer ")
	if !ok || !okToken || token == "" {
		return false
	}
	const audience = "labops-backups"
	body, _ := json.Marshal(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "spec": map[string]any{"token": token, "audiences": []string{audience}}})
	var review struct {
		Status struct {
			Authenticated bool
			Audiences     []string
			User          struct{ Username string }
		}
	}
	err := k.Do(ctx, "POST", "/apis/authentication.k8s.io/v1/tokenreviews", "application/json", bytes.NewReader(body), &review)
	return err == nil && review.Status.Authenticated && slices.Contains(review.Status.Audiences, audience) && review.Status.User.Username == "system:serviceaccount:backops:signal-bot"
}

func strictBody(r *http.Request, out any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(out) == nil && dec.Decode(new(any)) == io.EOF
}

func backupLock(ctx context.Context, tx pgx.Tx) error {
	var busy bool
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('labops.backup.queue'))"); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM backup_tasks WHERE status='pending')").Scan(&busy); err != nil {
		return err
	}
	if busy {
		return backups.ErrBusy
	}
	return nil
}

func mutateBackup(ctx context.Context, c *pgxpool.Conn, r *http.Request, actor string) (string, error) {
	tx, err := c.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err = backupLock(ctx, tx); err != nil {
		return "", err
	}
	result := "saved"
	var before, after any
	id, name := r.PathValue("id"), r.PathValue("name")
	switch {
	case id != "":
		var t backups.Target
		if !strictBody(r, &t) || !backups.ID.MatchString(id) || !backups.Label.MatchString(t.Name) ||
			!slices.Contains([]string{"critical", "telemetry"}, t.Tier) ||
			!slices.Contains([]string{"every_run", "weekly_sunday", "manual"}, t.Schedule) ||
			t.Node != "" && !alarm.NamespaceRE.MatchString(t.Node) {
			return "", backups.ErrInvalid
		}
		t.ID = id
		var permitted bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM backup_sources WHERE collector_type=$1 AND config_json=$2), (SELECT to_jsonb(t) FROM backup_targets t WHERE id=$3)`, t.Collector, t.Source, id).Scan(&permitted, &before); err != nil {
			return "", err
		}
		if !permitted {
			return "", backups.ErrInvalid
		}
		after = t
		_, err = tx.Exec(ctx, `INSERT INTO backup_targets(id,name,tier,collector_type,schedule_mode,enabled,node_pin,config_json) VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),$8)
 ON CONFLICT(id) DO UPDATE SET name=$2,tier=$3,collector_type=$4,schedule_mode=$5,enabled=$6,node_pin=nullif($7,''),config_json=$8`, id, t.Name, t.Tier, t.Collector, t.Schedule, t.Enabled, t.Node, t.Source)
	case name != "":
		if !backups.ID.MatchString(name) {
			return "", backups.ErrInvalid
		}
		var active bool
		if err = tx.QueryRow(ctx, `SELECT active_remote=$1,(SELECT to_jsonb(m) FROM backup_remotes m WHERE name=$1) FROM backup_settings`, name).Scan(&active, &before); err != nil {
			return "", err
		}
		if r.Method == "POST" {
			if before == nil || !strictBody(r, &struct{}{}) {
				return "", backups.ErrInvalid
			}
			result = "queued"
			after = map[string]string{"status": result}
			_, err = tx.Exec(ctx, "INSERT INTO backup_tasks(job_name,probe) VALUES($1,$2)", "probe-"+strings.ToLower(rand.Text()), name)
			if err == nil {
				_, err = tx.Exec(ctx, "UPDATE backup_remotes SET last_test_status='queued',last_tested_at=NULL WHERE name=$1", name)
			}
		} else {
			var m backups.Remote
			if !strictBody(r, &m) || !backups.Label.MatchString(m.Label) || !backups.RemotePath.MatchString(m.Path) || active && !m.Enabled {
				return "", backups.ErrInvalid
			}
			_, path, _ := strings.Cut(m.Path, ":")
			if connectors.IsVaultPath(path) {
				return "", backups.ErrInvalid
			}
			m.Name = name
			after = m
			// Preserve the repository identity once snapshots have been taken.
			var tag pgconn.CommandTag
			tag, err = tx.Exec(ctx, `INSERT INTO backup_remotes(name,label,rclone_remote,enabled) VALUES($1,$2,$3,$4)
 ON CONFLICT(name) DO UPDATE SET label=$2,rclone_remote=$3,enabled=$4,
 last_test_status=CASE WHEN backup_remotes.rclone_remote=$3 THEN backup_remotes.last_test_status END,
 last_tested_at=CASE WHEN backup_remotes.rclone_remote=$3 THEN backup_remotes.last_tested_at END
 WHERE backup_remotes.rclone_remote=$3 OR NOT EXISTS(SELECT FROM backup_runs WHERE remote_name=$1 AND status IN ('partial','succeeded','paused_delta'))`, name, m.Label, m.Path, m.Enabled)
			if err == nil && tag.RowsAffected() == 0 {
				return "", backups.ErrInvalid
			}
		}
	case r.Method == "PUT":
		var p backups.Settings
		if !strictBody(r, &p) || !p.Valid() {
			return "", backups.ErrInvalid
		}
		before, err = backups.LoadSettings(ctx, tx)
		if err != nil {
			return "", err
		}
		after = p
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, `UPDATE backup_settings SET enabled=$1,schedule_cron=$2,timezone=$3,window_enabled=$4,window_start=$5,window_end=$6,bwlimit_kbps=$7,keep_daily=$8,keep_weekly=$9,keep_monthly=$10,verify_every_n_runs=$11,max_delta_ratio=$12,min_free_disk_mb=$13,active_remote=$14,verify_subset_percent=$15,delta_lookback=$16,freshness_hours=$17,job_timeout_seconds=$18,job_ttl_seconds=$19,updated_at=now()
 WHERE EXISTS(SELECT FROM backup_remotes WHERE name=$14 AND enabled)`, p.Enabled, p.Cron, p.Zone, p.Window, p.Start, p.End, p.Bandwidth, p.Daily, p.Weekly, p.Monthly, p.VerifyEvery, p.Ratio, p.Margin, p.Remote, p.Subset, p.Lookback, p.Freshness, p.Timeout, p.TTL)
		if err == nil && tag.RowsAffected() == 0 {
			return "", backups.ErrInvalid
		}
		if err == nil {
			_, err = tx.Exec(ctx, "UPDATE backup_remotes SET is_primary=(name=$1)", p.Remote)
		}
	default:
		var req backups.Request
		if !strictBody(r, &req) {
			return "", backups.ErrInvalid
		}
		result, err = backups.QueueRun(ctx, tx, req, "manual", time.Now())
		after = map[string]any{"run_id": result, "request": req}
	}
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log(actor,scope,field,before_val,after_val,reason) VALUES($1,'backups',$2,$3,$4,$5)`, actor, r.URL.Path, before, after, r.Header.Get("X-Audit-Reason"))
	if err != nil {
		return "", err
	}
	return result, tx.Commit(ctx)
}
