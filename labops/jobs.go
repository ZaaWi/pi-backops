package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type JobRecord struct {
	ID         string     `json:"id"`
	Source     string     `json:"source"`
	Operation  string     `json:"operation"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	DurationMS int64      `json:"duration_ms"`
	SizeBytes  *int64     `json:"size_bytes"`
	Summary    string     `json:"summary"`
	Error      string     `json:"error"`
	Worker     *jobWorker `json:"worker,omitempty"`
}

type jobWorker struct {
	Name       string     `json:"name"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	DurationMS int64      `json:"duration_ms"`
}

type jobPage struct {
	Active  []JobRecord `json:"active"`
	History []JobRecord `json:"history"`
	Total   int         `json:"total"`
	Page    int         `json:"page"`
	Size    int         `json:"page_size"`
	Pages   int         `json:"total_pages"`
	Summary struct {
		Running   int `json:"running"`
		Succeeded int `json:"succeeded_24h"`
		Failed    int `json:"failed_24h"`
	} `json:"summary"`
	Zone     string `json:"timezone"`
	ReadOnly bool   `json:"read_only"`
}

func pageNumber(q url.Values, key string, fallback int) int {
	if !q.Has(key) {
		return fallback
	}
	n, err := strconv.ParseInt(q.Get(key), 10, 32)
	if err != nil {
		return 0
	}
	return int(n)
}

// One snapshot for totals, live queue and page. Workers are sequential tasks
// of one logical backup, so only standalone repository probes get their own row.
const jobsSQL = `
WITH jobs AS (
 SELECT run_id id,'backups' source,
 CASE mode WHEN 'full' THEN 'Full Backup' WHEN 'critical_only' THEN 'Critical Backup' ELSE 'Verify Repository' END operation,
 CASE WHEN trigger='scheduled' THEN trigger ELSE 'manual' END AS trigger,
 CASE WHEN status IN ('paused_delta','deferred_window') THEN 'partial' ELSE status END status,
 started_at,finished_at ended_at,CASE WHEN mode<>'verify_only' THEN added_bytes END size_bytes,
 CASE status WHEN 'paused_delta' THEN 'Paused at delta limit' WHEN 'deferred_window' THEN 'Deferred outside backup window'
 ELSE CASE WHEN mode<>'verify_only' THEN ''
 WHEN verify_level='metadata' THEN 'Metadata verification'
 WHEN verify_level='data_subset' THEN 'Data subset verification'
 ELSE 'Repository verification' END END summary,
 coalesce(error_message,'') error FROM backup_runs
 UNION ALL
 SELECT job_name,'backups','Test Repository','manual',CASE WHEN status='pending' THEN 'running' ELSE status END,
 created_at,ended_at,NULL,probe,'' FROM backup_tasks WHERE probe IS NOT NULL AND (ended_at IS NOT NULL OR status='pending')
 UNION ALL
 SELECT id,'cassetto',operation,trigger,status,started_at,ended_at,size_bytes,summary,error FROM cassetto_job_runs
), filtered AS (
 SELECT * FROM jobs WHERE ($1='all' OR source=$1) AND ($2='all' OR status=$2)
), history AS (SELECT * FROM filtered WHERE status<>'running')
SELECT (SELECT timezone FROM backup_settings),
 (SELECT count(*) FROM jobs WHERE status='running'),
 (SELECT count(*) FROM jobs WHERE status='succeeded' AND ended_at>=now()-interval '24 hours'),
 (SELECT count(*) FROM jobs WHERE status='failed' AND ended_at>=now()-interval '24 hours'),
 (SELECT count(*) FROM history),
 coalesce((SELECT jsonb_agg(a ORDER BY started_at DESC) FROM filtered a WHERE status='running'),'[]'),
 coalesce((SELECT jsonb_agg(h ORDER BY started_at DESC,id DESC) FROM
 (SELECT * FROM history ORDER BY started_at DESC,id DESC LIMIT $3 OFFSET $4) h),'[]')`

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
	p := jobPage{Page: pageNumber(q, "page", 1), Size: min(100, pageNumber(q, "page_size", 25)), ReadOnly: !s.mutations || os.Getenv("LABOPS_MUTATIONS") != "1"}
	if p.Page < 1 || p.Size < 1 || !slices.Contains([]string{"all", "backups", "cassetto"}, source) || !slices.Contains([]string{"all", "running", "succeeded", "partial", "failed", "cancelled"}, status) {
		writeJSONError(w, 400, "invalid job filters or page")
		return
	}
	ctx := r.Context()
	if s.backups == nil {
		writeJSONError(w, 503, "job history unavailable")
		return
	}
	c, err := s.backups.connect(ctx)
	if err == nil {
		defer c.Close(ctx)
		err = c.QueryRow(ctx, jobsSQL, source, status, p.Size, int64(p.Page-1)*int64(p.Size)).Scan(&p.Zone, &p.Summary.Running, &p.Summary.Succeeded, &p.Summary.Failed, &p.Total, &p.Active, &p.History)
	}
	if err != nil {
		writeJSONError(w, 503, "job history unavailable")
		return
	}
	if k, ok := s.api.(*kubeClient); ok {
		for i, j := range p.Active {
			if j.Source != "backups" {
				continue
			}
			var name string
			if err := c.QueryRow(ctx, `SELECT job_name FROM backup_tasks WHERE status='pending'
 AND (run_id=$1 OR (probe IS NOT NULL AND job_name=$1)) ORDER BY seq LIMIT 1`, j.ID).Scan(&name); err == nil {
				worker, err := backupWorkerJob(ctx, k, name)
				if err == nil && worker != nil && worker.Status.StartTime != nil && worker.Status.CompletionTime == nil {
					start := *worker.Status.StartTime
					p.Active[i].Worker = &jobWorker{Name: name, StartedAt: start, DurationMS: max(0, time.Since(start).Milliseconds())}
				}
			}
		}
	}
	p.Pages = max(1, (p.Total+p.Size-1)/p.Size)
	now := time.Now()
	for _, rows := range [][]JobRecord{p.Active, p.History} {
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

const backupJobsPath = "/apis/batch/v1/namespaces/backops/jobs"

type workerJob struct {
	Metadata struct {
		UID    string
		Labels map[string]string
	}
	Status struct {
		StartTime, CompletionTime *time.Time
	}
}

// Look up only the queue-owned Job. A pending task may still be waiting
// for the reconciler to create its worker.
func backupWorkerJob(ctx context.Context, k *kubeClient, name string) (*workerJob, error) {
	var job workerJob
	err := k.do(ctx, "GET", backupJobsPath+"/"+url.PathEscape(name), "", nil, &job)
	var status *kubeStatusError
	if errors.As(err, &status) && status.code == 404 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if job.Metadata.UID == "" || job.Metadata.Labels["app.kubernetes.io/name"] != "backup-worker" || job.Metadata.Labels["app.kubernetes.io/part-of"] != "backops" {
		return nil, errors.New("unexpected backup job identity")
	}
	return &job, nil
}

func deleteWorker(ctx context.Context, k *kubeClient, name string) error {
	job, err := backupWorkerJob(ctx, k, name)
	if err != nil || job == nil {
		return err
	}
	options := mustRaw(jobObject{"propagationPolicy": "Foreground", "preconditions": jobObject{"uid": job.Metadata.UID}})
	err = k.do(ctx, "DELETE", backupJobsPath+"/"+url.PathEscape(name), "application/json", bytes.NewReader(options), nil)
	var status *kubeStatusError
	if errors.As(err, &status) && status.code == 404 {
		return nil
	}
	return err
}

func (s *server) cancelJobHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor := strings.TrimSpace(r.Header.Get("X-LabOps-User"))
	if actor == "" {
		writeJSONError(w, 401, "authentication required")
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
	k, ok := s.api.(*kubeClient)
	if !ok || s.backups == nil || s.st == nil {
		writeJSONError(w, 503, "backup controller unavailable")
		return
	}
	err := s.cancelBackup(r.Context(), k, r.PathValue("id"), actor)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeJSONError(w, 409, "job is no longer running or does not support cancellation")
	case err != nil:
		writeJSONError(w, 503, "backup cancellation failed")
	default:
		writeJSON(w, 200, map[string]string{"status": "cancelled"})
	}
}

func (s *server) cancelBackup(ctx context.Context, k *kubeClient, id, actor string) error {
	c, err := s.backups.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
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
	if err = s.st.auditOnly(ctx, actor, "backups", "Cancel backup job", []auditEntry{{Field: "cancel", After: mustRaw(id)}}); err != nil {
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
	if err = deleteWorker(finish, k, name); err != nil {
		return err
	}
	return tx.Commit(finish)
}
