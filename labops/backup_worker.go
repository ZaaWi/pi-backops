package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func backupWorker(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("backup-worker", flag.ContinueOnError)
	run, target, probe := flags.String("run-id", "", ""), flags.String("target", "", ""), flags.String("probe", "", "")
	final := flags.Bool("finalize", false, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	c, err := newStore().connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	var locked bool
	if err = c.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext('labops.backup.worker'))").Scan(&locked); err != nil || !locked {
		return errBackupBusy
	}
	t, err := nextTask(ctx, c)
	if err != nil {
		return err
	}
	if flags.NArg() != 0 || t.Job != os.Getenv("BACKUP_JOB") || t.Run != *run || t.Target.ID != *target || t.Probe != *probe || *final != (t.Target.ID == "" && t.Probe == "") {
		return errInvalidBackup
	}
	r := t.execute(ctx, c)
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = t.finish(ctx, tx, r); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if r.Status == "failed" {
		return errors.New("worker failed")
	}
	return nil
}

type repository struct {
	policy                 backupSettings
	path, config, password string
}

func (repo repository) command(ctx context.Context, tool string, args ...string) *exec.Cmd {
	if tool == "restic" {
		opts := fmt.Sprintf("rclone.args=serve restic --stdio --bwlimit %dk", repo.policy.Bandwidth)
		args = append([]string{"--option", opts}, args...)
	}
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "RCLONE_CONFIG=" + repo.config, "RESTIC_PASSWORD_FILE=" + repo.password, "RESTIC_REPOSITORY=rclone:" + repo.path}
	return cmd
}

func (t backupTask) execute(ctx context.Context, c backupDB) backupResult {
	r := backupResult{Status: "failed", Message: "credential or policy error"}
	if !t.Policy.valid() || !remotePath.MatchString(t.Remote.Path) || !t.Remote.Enabled && t.Probe == "" {
		return r
	}
	if !t.Policy.allowed(t.Trigger, time.Now()) {
		return backupResult{Status: "deferred_window"}
	}
	// rclone refreshes tokens by rewriting its config. Keep that copy in RAM.
	repo := repository{t.Policy, t.Remote.Path, privateDir + "/rclone.conf", credentialDir + "/RESTIC_PASSWORD"}
	config, err := os.ReadFile(credentialDir + "/rclone.conf")
	if err != nil || len(config) == 0 || os.WriteFile(repo.config, config, 0600) != nil {
		return r
	}
	defer os.Remove(repo.config)
	if t.Probe != "" {
		if repo.probe(ctx, t.InitRepo) {
			return backupResult{Status: "succeeded"}
		}
		return r
	}
	if t.Target.ID == "" {
		return repo.finalize(ctx, c, t)
	}
	r.Message = t.Target.ID + " collection or disk margin failed"
	err = t.collect(ctx, func(path string) error {
		r = repo.upload(ctx, c, t, path)
		return nil
	})
	if err != nil {
		if errors.Is(err, errPostgresDump) {
			r.Message = t.Target.ID + " " + errPostgresDump.Error()
		} else if r.Message == "" {
			r.Message = t.Target.ID + " cleanup failed"
		}
		r.Status = "failed"
	}
	return r
}

// Only restic exit 10 denotes a missing repository. Authentication,
// connectivity and wrong-password errors must never cause initialization.
func (repo repository) probe(ctx context.Context, initRepo bool) bool {
	if initRepo {
		err := repo.command(ctx, "restic", "cat", "config").Run()
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 10 ||
				repo.command(ctx, "restic", "init").Run() != nil ||
				repo.command(ctx, "restic", "cat", "config").Run() != nil {
				return false
			}
		}
	}
	return repo.command(ctx, "rclone", "lsd", repo.path).Run() == nil
}

func deltaSpike(added int64, average *float64, ratio float64) bool {
	return average != nil && float64(added) > *average*ratio
}

func (repo repository) upload(ctx context.Context, c backupDB, t backupTask, path string) backupResult {
	r := backupResult{Status: "failed"}
	r.Message = t.Target.ID + " repository backup failed"
	if !t.Policy.allowed(t.Trigger, time.Now()) {
		r = backupResult{Status: "deferred_window"}
		return r
	}
	args := []string{"backup", "--json", "--host", t.Target.ID, "--tag", "run=" + t.Run, "--tag", "target=" + t.Target.ID, path}
	if t.Trigger == "scheduled" {
		var average *float64
		if err := c.QueryRow(ctx, `SELECT avg(added_bytes)::float8 FROM
 (SELECT q.added_bytes FROM backup_tasks q JOIN backup_runs b USING(run_id)
 WHERE target_id=$1 AND q.status='succeeded' AND remote_name=$2 ORDER BY seq DESC LIMIT $3) h`, t.Target.ID, t.Remote.Name, t.Policy.Lookback).Scan(&average); err != nil {
			return r
		}
		if average != nil {
			summary, err := repo.backup(ctx, append(args, "--dry-run")...)
			if err != nil {
				return r
			}
			if deltaSpike(summary.Added, average, t.Policy.Ratio) {
				r = backupResult{Status: "paused_delta", Message: fmt.Sprintf("%s delta paused, estimated %d bytes", t.Target.ID, summary.Added)}
				return r
			}
		}
	}
	if !t.Policy.allowed(t.Trigger, time.Now()) {
		r = backupResult{Status: "deferred_window"}
		return r
	}
	summary, err := repo.backup(ctx, args...)
	if err != nil {
		return r
	}
	r = backupResult{Status: "succeeded", Raw: summary.Raw, Added: summary.Added}
	return r
}

type resticSummary struct {
	Type  string `json:"message_type"`
	Raw   int64  `json:"total_bytes_processed"`
	Added int64  `json:"data_added"`
}
type resticSnapshot struct {
	ID      string
	Time    time.Time
	Tags    []string
	Summary resticSummary
}

func (repo repository) backup(ctx context.Context, args ...string) (resticSummary, error) {
	out, err := repo.command(ctx, "restic", args...).Output()
	if err != nil {
		return resticSummary{}, err
	}
	d := json.NewDecoder(bytes.NewReader(out))
	for {
		var s resticSummary
		if err = d.Decode(&s); err != nil {
			return s, err
		}
		if s.Type == "summary" {
			return s, nil
		}
	}
}

func (repo repository) finalize(ctx context.Context, c backupDB, t backupTask) backupResult {
	p := repo.policy
	r := backupResult{Status: "failed", Message: "repository verification failed"}
	var count int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM backup_runs WHERE verified AND remote_name=$1`, t.Remote.Name).Scan(&count); err != nil {
		return r
	}
	// A verification request is non-destructive. Group stable target hosts across
	// ephemeral Job names, changing snapshot paths and per-run tags.
	var forgetErr error
	if t.Mode != "verify_only" {
		forgetErr = repo.command(ctx, "restic", "forget", "--group-by", "host", "--keep-daily", strconv.Itoa(p.Daily), "--keep-weekly", strconv.Itoa(p.Weekly), "--keep-monthly", strconv.Itoa(p.Monthly), "--prune").Run()
	}
	r.Level = "metadata"
	if repo.command(ctx, "restic", "check").Run() != nil {
		return r
	}
	if (count+1)%p.VerifyEvery == 0 {
		r.Level = "data_subset"
		if repo.command(ctx, "restic", "check", fmt.Sprintf("--read-data-subset=%d%%", p.Subset)).Run() != nil {
			return r
		}
	}
	if forgetErr != nil {
		r.Message = "retention failed"
		return r
	}
	r.Message = "snapshot inventory failed"
	out, err := repo.command(ctx, "restic", "snapshots", "--json").Output()
	if err != nil || json.Unmarshal(out, &r.Snapshots) != nil {
		return r
	}
	var stats struct {
		Size int64 `json:"total_size"`
	}
	out, err = repo.command(ctx, "restic", "stats", "--mode", "raw-data", "--json").Output()
	if err != nil || json.Unmarshal(out, &stats) != nil {
		return r
	}
	r.Footprint = stats.Size
	r.Status = "succeeded"
	r.Message = ""
	return r
}

var resticID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (t backupTask) syncSnapshots(ctx context.Context, tx pgx.Tx, r backupResult) error {
	ids := []string{}
	for _, s := range r.Snapshots {
		if !resticID.MatchString(s.ID) {
			return errors.New("invalid snapshot id")
		}
		ids = append(ids, s.ID)
		var run, target string
		for _, tag := range s.Tags {
			if v, ok := strings.CutPrefix(tag, "run="); ok {
				run = v
			}
			if v, ok := strings.CutPrefix(tag, "target="); ok {
				target = v
			}
		}
		if run == "" || target == "" {
			continue
		}
		_, err := tx.Exec(ctx, `INSERT INTO backup_snapshots(snapshot_id,run_id,target_id,target_name,created_at,raw_bytes,added_bytes,tags,verified)
 SELECT $1,r.run_id,b.id,b.name,$4,$5,$6,$7,true FROM backup_targets b CROSS JOIN backup_runs r WHERE r.run_id=$2 AND b.id=$3 AND r.remote_name=$8
 ON CONFLICT(snapshot_id) DO UPDATE SET verified=true`, s.ID, run, target, s.Time, s.Summary.Raw, s.Summary.Added, s.Tags, t.Remote.Name)
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM backup_snapshots s USING backup_runs r WHERE s.run_id=r.run_id AND r.remote_name=$1 AND NOT(s.snapshot_id=ANY($2))`, t.Remote.Name, ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE backup_remotes SET footprint_bytes=$2 WHERE name=$1", t.Remote.Name, r.Footprint)
	return err
}
