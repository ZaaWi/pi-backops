package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"labops/internal/backups"
	"labops/internal/connectors"
	"labops/internal/jobs"
	"labops/internal/k8s"

	"github.com/jackc/pgx/v5"
)

func (s *server) runBackups(ctx context.Context) {
	if !s.mutations {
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
	var leader bool
	if err = tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtext('labops.backup.queue'))").Scan(&leader); err != nil || !leader {
		return err
	}
	t, err := backups.NextTask(ctx, tx)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = backups.QueueRun(ctx, tx, backups.Request{Mode: "full"}, "scheduled", time.Now())
		if errors.Is(err, backups.ErrBusy) {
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
	k := s.api.(*k8s.Client)
	const jobsPath = jobs.BackupJobsPath
	var list struct {
		Items []struct {
			Status struct {
				Conditions []struct{ Type, Status string }
			}
		}
	}
	if err = k.Get(ctx, jobsPath+"?fieldSelector=metadata.name%3D"+t.Job, &list); err != nil {
		return err
	}
	if len(list.Items) == 0 {
		if !t.Policy.Allowed(t.Trigger, time.Now()) {
			if err = t.Finish(ctx, tx, backups.Result{Status: "deferred_window"}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		// A Job waiting for a missing Secret would hold the queue lock
		// against first-time onboarding until its deadline. Fail it promptly.
		credentials, err := k.BackupCredentials(ctx)
		if err != nil {
			return err
		}
		status := connectors.StatusOf(credentials)
		if !status.HasConfig || !status.HasPassword {
			if err = t.Finish(ctx, tx, backups.Result{Status: "failed", Message: "backup credentials missing"}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		var deployment struct {
			Spec struct {
				Template struct {
					Spec struct{ Containers []k8s.ContainerSpec }
				}
			}
		}
		if err = k.Get(ctx, "/apis/apps/v1/namespaces/backops/deployments/labops", &deployment); err != nil {
			return err
		}
		for _, container := range deployment.Spec.Template.Spec.Containers {
			if container.Name == "labops" {
				body, e := json.Marshal(t.Manifest(container.Image))
				if e != nil {
					return e
				}
				if e = k.Do(ctx, "POST", jobsPath, "application/json", bytes.NewReader(body), nil); e != nil {
					// Retry transport failures and conflicts by looking for the same Job.
					var status *k8s.StatusError
					if errors.As(e, &status) && (status.Code == 400 || status.Code == 403 || status.Code == 422) {
						if err = t.Finish(ctx, tx, backups.Result{Status: "failed", Message: "Kubernetes rejected worker Job"}); err != nil {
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
			msg := backupTaskLabel(t) + ": Job terminated without a worker result"
			if err = t.Finish(ctx, tx, backups.Result{Status: "failed", Message: msg}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	return nil
}

func backupTaskLabel(t backups.Task) string {
	switch {
	case t.Target.ID != "":
		return t.Target.ID
	case t.Probe != "":
		return t.Probe
	default:
		return "finalize"
	}
}
