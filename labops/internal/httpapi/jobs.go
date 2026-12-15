package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"labops/internal/audit"
	"labops/internal/jobs"
	"labops/internal/k8s"

	"github.com/jackc/pgx/v5"
)

func (s *server) jobsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if strings.TrimSpace(r.Header.Get("X-LabOps-User")) == "" {
		writeJSONError(w, 401, "authentication required")
		return
	}
	q := r.URL.Query()
	source, status := q.Get("source"), q.Get("status")
	if source == "" {
		source = "all"
	}
	if status == "" {
		status = "all"
	}
	p := jobs.Page{Page: jobs.PageNumber(q, "page", 1), Size: min(100, jobs.PageNumber(q, "page_size", 25)), ReadOnly: !s.mutations}
	if p.Page < 1 || p.Size < 1 || !slices.Contains([]string{"all", "backups", "cassetto"}, source) || !slices.Contains([]string{"all", "running", "succeeded", "partial", "failed", "cancelled"}, status) {
		writeJSONError(w, 400, "invalid job filters or page")
		return
	}
	ctx := r.Context()
	if s.backups == nil {
		writeJSONError(w, 503, "job history unavailable")
		return
	}
	c, err := s.backups.Acquire(ctx)
	if err == nil {
		defer c.Release()
		err = c.QueryRow(ctx, jobs.LedgerSQL, source, status, p.Size, int64(p.Page-1)*int64(p.Size)).Scan(&p.Zone, &p.Summary.Running, &p.Summary.Succeeded, &p.Summary.Failed, &p.Total, &p.Active, &p.History)
	}
	if err != nil {
		writeJSONError(w, 503, "job history unavailable")
		return
	}
	if k, ok := s.api.(*k8s.Client); ok {
		for i, j := range p.Active {
			if j.Source != "backups" {
				continue
			}
			var name string
			if err := c.QueryRow(ctx, `SELECT job_name FROM backup_tasks WHERE status='pending'
 AND (run_id=$1 OR (probe IS NOT NULL AND job_name=$1)) ORDER BY seq LIMIT 1`, j.ID).Scan(&name); err == nil {
				worker, err := jobs.BackupWorkerJob(ctx, k, name)
				if err == nil && worker != nil && worker.Status.StartTime != nil && worker.Status.CompletionTime == nil {
					start := *worker.Status.StartTime
					p.Active[i].Worker = &jobs.Worker{Name: name, StartedAt: start, DurationMS: max(0, time.Since(start).Milliseconds())}
				}
			}
		}
	}
	p.Pages = max(1, (p.Total+p.Size-1)/p.Size)
	now := time.Now()
	for _, rows := range [][]jobs.Record{p.Active, p.History} {
		for i, j := range rows {
			end := now
			if j.EndedAt != nil {
				end = *j.EndedAt
			}
			rows[i].DurationMS = max(0, end.Sub(j.StartedAt).Milliseconds())
		}
	}
	writeJSON(w, 200, p)
}

func (s *server) cancelJobHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor := strings.TrimSpace(r.Header.Get("X-LabOps-User"))
	if actor == "" {
		writeJSONError(w, 401, "authentication required")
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
	k, ok := s.api.(*k8s.Client)
	if !ok || s.backups == nil || s.st == nil {
		writeJSONError(w, 503, "backup controller unavailable")
		return
	}
	err := s.cancelBackup(r.Context(), k, r.PathValue("id"), actor, r.Header.Get("X-Audit-Reason"))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeJSONError(w, 409, "job is no longer running or does not support cancellation")
	case err != nil:
		writeJSONError(w, 503, "backup cancellation failed")
	default:
		writeJSON(w, 200, map[string]string{"status": "cancelled"})
	}
}

func (s *server) cancelBackup(ctx context.Context, k *k8s.Client, id, actor, reason string) error {
	c, err := s.backups.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('labops.backup.queue'))"); err != nil {
		return err
	}
	// Lock in the same order as worker completion. Never accept a Kubernetes
	// resource name directly from the path.
	var name string
	err = tx.QueryRow(ctx, `SELECT job_name FROM backup_tasks WHERE status='pending' AND
 (run_id=$1 OR (probe IS NOT NULL AND job_name=$1)) ORDER BY seq LIMIT 1 FOR UPDATE`, id).Scan(&name)
	if err != nil {
		return err
	}
	if err = audit.Append(ctx, tx, actor, "backups", reason, []audit.Entry{{Field: "cancel", After: mustRaw(id)}}); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE backup_tasks SET status='cancelled',ended_at=clock_timestamp()
 WHERE status='pending' AND (run_id=$1 OR job_name=$2)`, id, name); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE backup_runs SET status='cancelled',finished_at=clock_timestamp() WHERE run_id=$1 AND status='running'", id); err != nil {
		return err
	}
	// Once deletion begins, finish the transaction even if the browser closes.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err = jobs.DeleteWorker(finish, k, name); err != nil {
		return err
	}
	return tx.Commit(finish)
}
