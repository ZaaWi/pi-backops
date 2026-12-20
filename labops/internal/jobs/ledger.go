package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"

	"labops/internal/backups"
	"labops/internal/k8s"
)

type Record struct {
	ID            string     `json:"id"`
	Source        string     `json:"source"`
	Operation     string     `json:"operation"`
	Trigger       string     `json:"trigger"`
	Status        string     `json:"status"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at"`
	DurationMS    int64      `json:"duration_ms"`
	SizeBytes     *int64     `json:"size_bytes"`
	Summary       string     `json:"summary"`
	Error         string     `json:"error"`
	TokensIn      *int64     `json:"tokens_in,omitempty"`
	TokensOut     *int64     `json:"tokens_out,omitempty"`
	SessionID     string     `json:"opencode_session_id,omitempty"`
	ExecutionMode string     `json:"execution_mode,omitempty"`
	Worker        *Worker    `json:"worker,omitempty"`
}

type Worker struct {
	Name       string     `json:"name"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	DurationMS int64      `json:"duration_ms"`
}

type Page struct {
	Active  []Record `json:"active"`
	History []Record `json:"history"`
	Total   int      `json:"total"`
	Page    int      `json:"page"`
	Size    int      `json:"page_size"`
	Pages   int      `json:"total_pages"`
	Summary struct {
		Running   int `json:"running"`
		Succeeded int `json:"succeeded_24h"`
		Failed    int `json:"failed_24h"`
	} `json:"summary"`
	AIUnavailable bool   `json:"ai_unavailable,omitempty"`
	Zone          string `json:"timezone"`
	ReadOnly      bool   `json:"read_only"`
}

func PageNumber(q url.Values, key string, fallback int) int {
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
const LedgerSQL = `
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
 coalesce(error_message,'') error,NULL::bigint tokens_in,NULL::bigint tokens_out,NULL::text opencode_session_id,NULL::bigint duration_ms,NULL::text execution_mode FROM backup_runs
 UNION ALL
 SELECT job_name,'backups','Test Repository','manual',CASE WHEN status='pending' THEN 'running' ELSE status END,
 created_at,ended_at,NULL,probe,'',NULL,NULL,NULL,NULL,NULL FROM backup_tasks WHERE probe IS NOT NULL AND (ended_at IS NOT NULL OR status='pending')
 UNION ALL
 SELECT id,'cassetto',operation,trigger,status,started_at,ended_at,size_bytes,summary,error,NULL,NULL,NULL,NULL,NULL FROM cassetto_job_runs
 UNION ALL
 SELECT id,source,operation,trigger,status,started_at,ended_at,NULL,summary,error,tokens_in,tokens_out,opencode_session_id,duration_ms,execution_mode
 FROM jsonb_to_recordset($5::jsonb) AS a(id text,source text,operation text,trigger text,status text,
 started_at timestamptz,ended_at timestamptz,summary text,error text,tokens_in bigint,tokens_out bigint,opencode_session_id text,duration_ms bigint,execution_mode text)
), filtered AS (
 SELECT * FROM jobs WHERE ($1='all' OR source=$1) AND ($2='all' OR status=$2)
), history AS (SELECT * FROM filtered WHERE status NOT IN ('running','queued'))
SELECT (SELECT timezone FROM backup_settings),
 (SELECT count(*) FROM jobs WHERE status IN ('running','queued')),
 (SELECT count(*) FROM jobs WHERE status='succeeded' AND ended_at>=now()-interval '24 hours'),
 (SELECT count(*) FROM jobs WHERE status IN ('failed','aborted','timed_out','interrupted') AND ended_at>=now()-interval '24 hours'),
 (SELECT count(*) FROM history),
 coalesce((SELECT jsonb_agg(a ORDER BY started_at DESC) FROM filtered a WHERE status IN ('running','queued')),'[]'),
 coalesce((SELECT jsonb_agg(h ORDER BY started_at DESC,id DESC) FROM
 (SELECT * FROM history ORDER BY started_at DESC,id DESC LIMIT $3 OFFSET $4) h),'[]')`

const BackupJobsPath = "/apis/batch/v1/namespaces/backops/jobs"

type WorkerJob struct {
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
func BackupWorkerJob(ctx context.Context, k *k8s.Client, name string) (*WorkerJob, error) {
	var job WorkerJob
	err := k.Do(ctx, "GET", BackupJobsPath+"/"+url.PathEscape(name), "", nil, &job)
	var status *k8s.StatusError
	if errors.As(err, &status) && status.Code == 404 {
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

func DeleteWorker(ctx context.Context, k *k8s.Client, name string) error {
	job, err := BackupWorkerJob(ctx, k, name)
	if err != nil || job == nil {
		return err
	}
	options, _ := json.Marshal(backups.JobObject{"propagationPolicy": "Foreground", "preconditions": backups.JobObject{"uid": job.Metadata.UID}})
	err = k.Do(ctx, "DELETE", BackupJobsPath+"/"+url.PathEscape(name), "application/json", bytes.NewReader(options), nil)
	var status *k8s.StatusError
	if errors.As(err, &status) && status.Code == 404 {
		return nil
	}
	return err
}
