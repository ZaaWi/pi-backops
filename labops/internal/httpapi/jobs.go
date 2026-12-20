package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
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
	if p.Page < 1 || p.Size < 1 || !slices.Contains([]string{"all", "backups", "cassetto", "ai"}, source) || !slices.Contains([]string{"all", "running", "succeeded", "partial", "failed", "cancelled", "queued", "timed_out", "aborted", "interrupted"}, status) {
		writeJSONError(w, 400, "invalid job filters or page")
		return
	}
	ai := []jobs.Record{}
	if source == "all" || source == "ai" {
		runs, err := s.aiJobs(r.Context())
		if err == nil {
			ai = runs
		} else if source == "ai" {
			writeJSONError(w, 503, "AI run history unavailable")
			return
		} else {
			p.AIUnavailable = !errors.Is(err, errAIConfig)
		}
	}
	if source == "ai" {
		writeJSON(w, 200, aiJobPage(p, ai, status))
		return
	}
	data, _ := json.Marshal(ai)
	ctx := r.Context()
	if s.backups == nil {
		writeJSONError(w, 503, "job history unavailable")
		return
	}
	c, err := s.backups.Acquire(ctx)
	if err == nil {
		defer c.Release()
		err = c.QueryRow(ctx, jobs.LedgerSQL, source, status, p.Size, int64(p.Page-1)*int64(p.Size), string(data)).Scan(&p.Zone, &p.Summary.Running, &p.Summary.Succeeded, &p.Summary.Failed, &p.Total, &p.Active, &p.History)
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
			if j.Source == "ai" {
				continue
			}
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
	if id, ai := strings.CutPrefix(r.PathValue("id"), "ai:"); ai {
		if !validRunID(id) {
			writeJSONError(w, 400, "invalid run ID")
			return
		}
		s.proxyAI(w, r, "/runs/"+id+"/cancel")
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

func validRunID(raw string) bool {
	id, err := strconv.ParseInt(raw, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == raw
}

func (s *server) jobDetails(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("X-LabOps-User")) == "" {
		writeJSONError(w, 401, "authentication required")
		return
	}
	id, ok := strings.CutPrefix(r.PathValue("id"), "ai:")
	if !ok || !validRunID(id) {
		http.NotFound(w, r)
		return
	}
	// Forward the full run trace so the drawer receives current OpenCode progress and routing details.
	w.Header().Set("Cache-Control", "no-store")
	s.proxyAI(w, r, "/runs/"+id)
}

func (s *server) aiJobs(ctx context.Context) ([]jobs.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	res, err := s.aiRequest(ctx, "GET", "/runs", "summary=true", nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var runs []struct {
		ID            int64      `json:"id"`
		TaskID        int64      `json:"task_id"`
		TaskName      string     `json:"task_name"`
		Trigger       string     `json:"trigger"`
		Status        string     `json:"status"`
		Created       time.Time  `json:"created_at"`
		Started       *time.Time `json:"started_at"`
		Finished      *time.Time `json:"finished_at"`
		Duration      *int64     `json:"duration_ms"`
		Model         *string    `json:"model_used"`
		Requested     string     `json:"requested_model"`
		Error         *string    `json:"error_text"`
		TokensIn      *int64     `json:"tokens_in"`
		TokensOut     *int64     `json:"tokens_out"`
		SessionID     string     `json:"opencode_session_id"`
		ExecutionMode string     `json:"execution_mode"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if res.StatusCode != http.StatusOK || err != nil || json.Unmarshal(raw, &runs) != nil {
		return nil, errors.New("invalid AI run history")
	}
	rows := make([]jobs.Record, 0, len(runs))
	for _, r := range runs {
		if r.ID < 1 || r.Created.IsZero() {
			continue
		}
		j := jobs.Record{
			ID: fmt.Sprintf("ai:%d", r.ID), Source: "ai", Operation: fmt.Sprintf("AI task #%d", r.TaskID),
			Trigger: r.Trigger, Status: r.Status, StartedAt: r.Created, EndedAt: r.Finished, Summary: r.Requested,
			TokensIn: r.TokensIn, TokensOut: r.TokensOut, SessionID: r.SessionID, ExecutionMode: r.ExecutionMode,
		}
		if r.TaskName != "" {
			j.Operation = r.TaskName
		}
		if r.Model != nil {
			j.Summary = *r.Model
		}
		if r.Error != nil {
			j.Error = *r.Error
		}
		if r.Started != nil {
			j.StartedAt = *r.Started
		}
		if r.Duration != nil {
			j.DurationMS = *r.Duration
		} else if r.Status == "running" {
			j.DurationMS = max(0, time.Since(j.StartedAt).Milliseconds())
		}
		rows = append(rows, j)
	}
	return rows, nil
}

func aiJobPage(p jobs.Page, rows []jobs.Record, status string) jobs.Page {
	p.Zone = "UTC"
	p.Active, p.History = []jobs.Record{}, []jobs.Record{}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].StartedAt.After(rows[j].StartedAt) })
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, j := range rows {
		active := j.Status == "running" || j.Status == "queued"
		if active {
			p.Summary.Running++
		}
		if j.EndedAt != nil && !j.EndedAt.Before(cutoff) {
			switch j.Status {
			case "succeeded":
				p.Summary.Succeeded++
			case "failed", "timed_out", "aborted", "interrupted":
				p.Summary.Failed++
			}
		}
		if status != "all" && j.Status != status {
			continue
		}
		if active {
			p.Active = append(p.Active, j)
			continue
		}
		p.Total++
		if int64(p.Total) > int64(p.Page-1)*int64(p.Size) && len(p.History) < p.Size {
			p.History = append(p.History, j)
		}
	}
	p.Pages = max(1, (p.Total+p.Size-1)/p.Size)
	return p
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
