package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

type backupTask struct {
	InitRepo                       bool
	Job, Run, Probe, Trigger, Mode string
	Target                         backupTarget
	Remote                         backupRemote
	Policy                         backupSettings
}

func nextTask(ctx context.Context, c backupDB) (backupTask, error) {
	var t backupTask
	err := c.QueryRow(ctx, `SELECT q.init_repo,q.job_name,coalesce(q.run_id,''),coalesce(q.probe,''),coalesce(r.trigger,''),coalesce(r.mode,''),coalesce(to_jsonb(b),'{}'),to_jsonb(m),to_jsonb(s)
 FROM backup_tasks q CROSS JOIN backup_settings s LEFT JOIN backup_runs r USING(run_id)
 LEFT JOIN backup_targets b ON b.id=q.target_id JOIN backup_remotes m ON m.name=coalesce(q.probe,r.remote_name)
 WHERE q.status='pending' ORDER BY q.seq LIMIT 1`).Scan(&t.InitRepo, &t.Job, &t.Run, &t.Probe, &t.Trigger, &t.Mode, &t.Target, &t.Remote, &t.Policy)
	return t, err
}

func (s *server) runBackups(ctx context.Context) {
	if os.Getenv("LABOPS_MUTATIONS") != "1" || !s.mutations {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := s.backupTick(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Print("backup reconciliation failed, retrying")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *server) backupTick(ctx context.Context) error {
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
	var leader bool
	if err = tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtext('labops.backup.queue'))").Scan(&leader); err != nil || !leader {
		return err
	}
	t, err := nextTask(ctx, tx)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = queueRun(ctx, tx, backupRequest{Mode: "full"}, "scheduled", time.Now())
		if errors.Is(err, errBackupBusy) {
			return nil
		}
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	k := s.api.(*kubeClient)
	const jobs = "/apis/batch/v1/namespaces/backops/jobs"
	var list struct {
		Items []struct {
			Status struct {
				Conditions []struct{ Type, Status string }
			}
		}
	}
	if err = k.Get(ctx, jobs+"?fieldSelector=metadata.name%3D"+t.Job, &list); err != nil {
		return err
	}
	if len(list.Items) == 0 {
		if !t.Policy.allowed(t.Trigger, time.Now()) {
			if err = t.finish(ctx, tx, backupResult{Status: "deferred_window"}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		// A Job waiting for a missing Secret would hold the queue lock
		// against first-time onboarding until its deadline. Fail it promptly.
		credentials, err := k.backupCredentials(ctx)
		if err != nil {
			return err
		}
		status := statusOf(credentials)
		if !status.HasConfig || !status.HasPassword {
			if err = t.finish(ctx, tx, backupResult{Status: "failed", Message: "backup credentials missing"}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		var deployment struct {
			Spec struct {
				Template struct {
					Spec struct{ Containers []containerSpec }
				}
			}
		}
		if err = k.Get(ctx, "/apis/apps/v1/namespaces/backops/deployments/labops", &deployment); err != nil {
			return err
		}
		for _, container := range deployment.Spec.Template.Spec.Containers {
			if container.Name == "labops" {
				body, e := json.Marshal(t.manifest(container.Image))
				if e != nil {
					return e
				}
				if e = k.do(ctx, "POST", jobs, "application/json", bytes.NewReader(body), nil); e != nil {
					// Retry transport failures and conflicts by looking for the same Job.
					var status *kubeStatusError
					if errors.As(e, &status) && (status.code == 400 || status.code == 403 || status.code == 422) {
						if err = t.finish(ctx, tx, backupResult{Status: "failed", Message: "Kubernetes rejected worker Job"}); err != nil {
							return err
						}
						return tx.Commit(ctx)
					}
					return e
				}
				return nil
			}
		}
		return errors.New("worker image unavailable")
	}
	for _, condition := range list.Items[0].Status.Conditions {
		if condition.Status == "True" && (condition.Type == "Failed" || condition.Type == "Complete") {
			if err = t.finish(ctx, tx, backupResult{Status: "failed", Message: "Job terminated without a worker result"}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	return nil
}

type jobObject = map[string]any

func (t backupTask) manifest(image string) jobObject {
	// The database CronJob owns the privileged dump. Workers only read its published files.
	if t.Target.Collector == "postgres" {
		t.Target.Source.Claim = "backup-postgres"
		t.Target.Node = "the-bear"
	}
	labels := jobObject{"app.kubernetes.io/name": "backup-worker", "app.kubernetes.io/part-of": "backops"}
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
	volumes := []jobObject{
		{"name": "tmp", "emptyDir": jobObject{}},
		{"name": "private", "emptyDir": jobObject{"medium": "Memory"}},
		{"name": "credentials", "secret": jobObject{"secretName": "backup-credentials", "defaultMode": 0400}},
	}
	mounts := []jobObject{
		{"name": "tmp", "mountPath": "/tmp"},
		{"name": "private", "mountPath": privateDir},
		{"name": "credentials", "mountPath": credentialDir, "readOnly": true},
	}
	if t.Target.Source.Claim != "" {
		ro := t.Target.Collector != "prometheus_tsdb"
		volumes = append(volumes, jobObject{"name": "source", "persistentVolumeClaim": jobObject{"claimName": t.Target.Source.Claim, "readOnly": ro}})
		mounts = append(mounts, jobObject{"name": "source", "mountPath": sourceDir, "readOnly": ro})
	}
	envs := []jobObject{{"name": "BACKUP_JOB", "value": t.Job}, {"name": "HOME", "value": "/tmp"}}
	for _, key := range []string{"PG_HOST", "PG_DB", "PG_PORT", "PG_USER", "PG_PASSWORD"} {
		envs = append(envs, jobObject{"name": key, "valueFrom": jobObject{"secretKeyRef": jobObject{"name": "labops-db-credentials", "key": key}}})
	}
	if t.Target.Collector == "prometheus_tsdb" {
		envs = append(envs, jobObject{"name": "PROMETHEUS_URL", "value": os.Getenv("PROMETHEUS_URL")})
	}
	// Root is needed for owner-only source files. No host namespaces or hostPath.
	caps := jobObject{"drop": []string{"ALL"}}
	if t.Target.Source.Claim != "" {
		caps["add"] = []string{"DAC_OVERRIDE"}
	}
	container := jobObject{
		"name": "worker", "image": image, "args": args, "env": envs, "volumeMounts": mounts,
		"securityContext": jobObject{
			"runAsUser": 0, "allowPrivilegeEscalation": false,
			"readOnlyRootFilesystem": true, "capabilities": caps,
		},
		"resources": jobObject{
			"requests": jobObject{"cpu": "100m", "memory": "256Mi"},
			"limits":   jobObject{"cpu": "1", "memory": "1Gi"},
		},
	}
	pod := jobObject{
		"restartPolicy":                "Never",
		"automountServiceAccountToken": keys,
		"serviceAccountName":           "backup-worker",
		"securityContext":              jobObject{"seccompProfile": jobObject{"type": "RuntimeDefault"}},
		"volumes":                      volumes,
		"containers":                   []jobObject{container},
	}
	if keys {
		pod["serviceAccountName"] = "backup-key-reader"
	}
	if t.Target.Node != "" {
		pod["nodeSelector"] = jobObject{"kubernetes.io/hostname": t.Target.Node}
	}
	return jobObject{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": jobObject{"name": t.Job, "namespace": "backops", "labels": labels},
		"spec": jobObject{
			"backoffLimit":            0,
			"ttlSecondsAfterFinished": t.Policy.TTL,
			"activeDeadlineSeconds":   t.Policy.Timeout,
			"template":                jobObject{"metadata": jobObject{"labels": labels}, "spec": pod},
		},
	}
}

type backupResult struct {
	Status, Message, Level string
	Raw, Added, Footprint  int64
	Snapshots              []resticSnapshot
}

func (t backupTask) finish(ctx context.Context, tx pgx.Tx, r backupResult) error {
	tag, err := tx.Exec(ctx, `UPDATE backup_tasks SET status=$2,added_bytes=$3 WHERE job_name=$1 AND status='pending'`, t.Job, r.Status, r.Added)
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
