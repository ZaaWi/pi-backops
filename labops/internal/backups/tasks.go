package backups

import (
	"context"
	"os"

	"github.com/jackc/pgx/v5"
)

type Task struct {
	InitRepo                       bool
	Job, Run, Probe, Trigger, Mode string
	Target                         Target
	Remote                         Remote
	Policy                         Settings
}

func NextTask(ctx context.Context, c backupDB) (Task, error) {
	var t Task
	err := c.QueryRow(ctx, `SELECT q.init_repo,q.job_name,coalesce(q.run_id,''),coalesce(q.probe,''),coalesce(r.trigger,''),coalesce(r.mode,''),coalesce(to_jsonb(b),'{}'),to_jsonb(m),to_jsonb(s)
 FROM backup_tasks q CROSS JOIN backup_settings s LEFT JOIN backup_runs r USING(run_id)
 LEFT JOIN backup_targets b ON b.id=q.target_id JOIN backup_remotes m ON m.name=coalesce(q.probe,r.remote_name)
 WHERE q.status='pending' ORDER BY q.seq LIMIT 1`).Scan(&t.InitRepo, &t.Job, &t.Run, &t.Probe, &t.Trigger, &t.Mode, &t.Target, &t.Remote, &t.Policy)
	return t, err
}

type JobObject = map[string]any

func (t Task) Manifest(image string) JobObject {
	// The database CronJob owns the privileged dump. Workers only read its published files.
	if t.Target.Collector == "postgres" {
		t.Target.Source.Claim = "backup-postgres"
		t.Target.Node = os.Getenv("BACKUP_POSTGRES_NODE")
	}
	labels := JobObject{"app.kubernetes.io/name": "backup-worker", "app.kubernetes.io/part-of": "backops"}
	args := []string{"backup-worker", "--run-id", t.Run}
	switch {
	case t.Probe != "":
		args = []string{"backup-worker", "--probe", t.Probe}
	case t.Target.ID == "":
		args = append(args, "--finalize")
	default:
		args = append(args, "--target", t.Target.ID)
	}
	keys := t.Target.Collector == "sealed_secrets"
	volumes := []JobObject{
		{"name": "tmp", "emptyDir": JobObject{}},
		{"name": "private", "emptyDir": JobObject{"medium": "Memory"}},
		{"name": "credentials", "secret": JobObject{"secretName": "backup-credentials", "defaultMode": 0400}},
	}
	mounts := []JobObject{
		{"name": "tmp", "mountPath": "/tmp"},
		{"name": "private", "mountPath": privateDir},
		{"name": "credentials", "mountPath": credentialDir, "readOnly": true},
	}
	if t.Target.Source.Claim != "" {
		ro := t.Target.Collector != "prometheus_tsdb"
		volumes = append(volumes, JobObject{"name": "source", "persistentVolumeClaim": JobObject{"claimName": t.Target.Source.Claim, "readOnly": ro}})
		mounts = append(mounts, JobObject{"name": "source", "mountPath": sourceDir, "readOnly": ro})
	}
	envs := []JobObject{{"name": "BACKUP_JOB", "value": t.Job}, {"name": "HOME", "value": "/tmp"}}
	for _, key := range []string{"PG_HOST", "PG_DB", "PG_PORT", "PG_USER", "PG_PASSWORD"} {
		envs = append(envs, JobObject{"name": key, "valueFrom": JobObject{"secretKeyRef": JobObject{"name": "labops-db-credentials", "key": key}}})
	}
	if t.Target.Collector == "prometheus_tsdb" {
		envs = append(envs, JobObject{"name": "PROMETHEUS_URL", "value": os.Getenv("PROMETHEUS_URL")})
	}
	// Root is needed for owner-only source files. No host namespaces or hostPath.
	caps := JobObject{"drop": []string{"ALL"}}
	if t.Target.Source.Claim != "" {
		caps["add"] = []string{"DAC_OVERRIDE"}
	}
	container := JobObject{
		"name": "worker", "image": image, "args": args, "env": envs, "volumeMounts": mounts,
		"securityContext": JobObject{
			"runAsUser": 0, "allowPrivilegeEscalation": false,
			"readOnlyRootFilesystem": true, "capabilities": caps,
		},
		"resources": JobObject{
			"requests": JobObject{"cpu": "100m", "memory": "256Mi"},
			"limits":   JobObject{"cpu": "1", "memory": "1Gi"},
		},
	}
	pod := JobObject{
		"restartPolicy":                "Never",
		"automountServiceAccountToken": keys,
		"serviceAccountName":           "backup-worker",
		"securityContext":              JobObject{"seccompProfile": JobObject{"type": "RuntimeDefault"}},
		"volumes":                      volumes,
		"containers":                   []JobObject{container},
	}
	if keys {
		pod["serviceAccountName"] = "backup-key-reader"
	}
	if t.Target.Node != "" {
		pod["nodeSelector"] = JobObject{"kubernetes.io/hostname": t.Target.Node}
	}
	return JobObject{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": JobObject{"name": t.Job, "namespace": "backops", "labels": labels},
		"spec": JobObject{
			"backoffLimit":            0,
			"ttlSecondsAfterFinished": t.Policy.TTL,
			"activeDeadlineSeconds":   t.Policy.Timeout,
			"template":                JobObject{"metadata": JobObject{"labels": labels}, "spec": pod},
		},
	}
}

type Result struct {
	Status, Message, Level string
	Raw, Added, Footprint  int64
	Snapshots              []ResticSnapshot
}

func (t Task) Finish(ctx context.Context, tx pgx.Tx, r Result) error {
	tag, err := tx.Exec(ctx, `UPDATE backup_tasks SET status=$2,ended_at=now(),added_bytes=$3 WHERE job_name=$1 AND status='pending'`, t.Job, r.Status, r.Added)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if t.Probe != "" {
		_, err = tx.Exec(ctx, "UPDATE backup_remotes SET last_tested_at=now(),last_test_status=$2 WHERE name=$1", t.Probe, r.Status)
		return err
	}
	final := t.Target.ID == ""
	if !final {
		_, err = tx.Exec(ctx, `UPDATE backup_targets SET last_status=$2,last_run_at=now(),last_raw_bytes=$3,last_added_bytes=$4 WHERE id=$1`, t.Target.ID, r.Status, r.Raw, r.Added)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE backup_runs SET raw_bytes=raw_bytes+$2,added_bytes=added_bytes+$3,
 error_message=nullif(concat_ws(', ',error_message,nullif($4,'')),'') WHERE run_id=$1`, t.Run, r.Raw, r.Added, r.Message)
		if err != nil {
			return err
		}
		if r.Status != "paused_delta" && r.Status != "deferred_window" {
			return nil
		}
		_, err = tx.Exec(ctx, "UPDATE backup_tasks SET status='skipped' WHERE run_id=$1 AND status='pending'", t.Run)
		if err != nil {
			return err
		}
		r.Message = ""
	}
	verified := final && r.Status == "succeeded"
	if verified {
		if err = t.syncSnapshots(ctx, tx, r); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT CASE WHEN bool_and(status='failed') THEN 'failed' WHEN bool_or(status='failed') THEN 'partial' ELSE 'succeeded' END FROM backup_tasks WHERE run_id=$1 AND target_id IS NOT NULL`, t.Run).Scan(&r.Status); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE backup_runs SET status=$2,finished_at=now(),verified=$3,verify_level=coalesce(nullif($4,''),'none'),error_message=nullif(concat_ws(', ',nullif(error_message,''),nullif($5,'')),'') WHERE run_id=$1`, t.Run, r.Status, verified, r.Level, r.Message)
	return err
}
