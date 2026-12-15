package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"
)

//go:embed database/backup-schema.yaml
var backupSchema []byte

func migrateBackups(ctx context.Context, c *pgx.Conn) error {
	var cm configMap
	if err := yaml.Unmarshal(backupSchema, &cm); err != nil {
		return err
	}
	sql := cm.Data["schema.sql"]
	if sql == "" {
		return errors.New("missing backup migration")
	}
	_, err := c.Exec(ctx, sql+`
ALTER TABLE backup_remotes ADD COLUMN IF NOT EXISTS oauth_client_id TEXT NOT NULL DEFAULT '';
UPDATE cassetto_job_runs SET
 size_bytes=coalesce(size_bytes,substring(summary from '([0-9]+) bytes')::bigint),
 items_count=coalesce(items_count,substring(summary from '([0-9]+) items?')::bigint),
 summary=CASE
   WHEN summary LIKE '%bytes evicted' THEN 'Hot-cache eviction completed (estimated size)'
   WHEN summary LIKE '%bytes synced' THEN regexp_replace(summary,' / [0-9]+ bytes synced$', ' synced')
   ELSE trim(regexp_replace(summary, ',? *[0-9]+ bytes( staged)?', '', 'g'))
 END
 WHERE summary ~ '[0-9]+ bytes';`)
	return err
}

type backupSettings struct {
	Enabled     bool    `json:"enabled"`
	Cron        string  `json:"schedule_cron"`
	Zone        string  `json:"timezone"`
	Window      bool    `json:"window_enabled"`
	Start       string  `json:"window_start"`
	End         string  `json:"window_end"`
	Bandwidth   int     `json:"bwlimit_kbps"`
	Daily       int     `json:"keep_daily"`
	Weekly      int     `json:"keep_weekly"`
	Monthly     int     `json:"keep_monthly"`
	VerifyEvery int     `json:"verify_every_n_runs"`
	Subset      int     `json:"verify_subset_percent"`
	Ratio       float64 `json:"max_delta_ratio"`
	Lookback    int     `json:"delta_lookback"`
	Margin      int     `json:"min_free_disk_mb"`
	Timeout     int     `json:"job_timeout_seconds"`
	TTL         int     `json:"job_ttl_seconds"`
	Freshness   int     `json:"freshness_hours"`
	Remote      string  `json:"active_remote"`
}
type backupRemote struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Path    string `json:"rclone_remote"`
	Enabled bool   `json:"enabled"`
}
type backupSource struct {
	Claim string   `json:"claim,omitempty"`
	Paths []string `json:"paths,omitempty"`
}
type backupTarget struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Tier      string       `json:"tier"`
	Collector string       `json:"collector_type"`
	Schedule  string       `json:"schedule_mode"`
	Enabled   bool         `json:"enabled"`
	Node      string       `json:"node_pin"`
	Source    backupSource `json:"config_json"`
}

var backupID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
var remotePath = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*:([a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*)?$`)
var backupLabel = regexp.MustCompile(`^[\pL\pN][\pL\pN ()_.-]{0,79}$`)
var errInvalidBackup = errors.New("invalid backup configuration or target selection")
var errBackupBusy = errors.New("backup or probe in progress")

func (p backupSettings) next(now time.Time) (time.Time, error) {
	if len(strings.Fields(p.Cron)) != 5 || strings.ContainsAny(p.Cron, "@=") || p.Zone == "" || p.Zone == "Local" {
		return time.Time{}, errInvalidBackup
	}
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return time.Time{}, errInvalidBackup
	}
	spec, err := cron.ParseStandard(p.Cron)
	if err != nil {
		return time.Time{}, errInvalidBackup
	}
	next := spec.Next(now.In(loc))
	if next.IsZero() {
		return next, errInvalidBackup
	}
	return next, nil
}
func (p backupSettings) valid() bool {
	_, err := p.next(time.Now())
	for _, s := range []string{p.Start, p.End} {
		if t, e := time.Parse("15:04", s); e != nil || t.Format("15:04") != s {
			return false
		}
	}
	return err == nil && p.Bandwidth > 0 && backupID.MatchString(p.Remote) &&
		min(p.Daily, p.Weekly, p.Monthly) >= 0 && max(p.Daily, p.Weekly, p.Monthly) > 0 &&
		p.VerifyEvery > 0 && p.Subset > 0 && p.Subset <= 100 &&
		p.Ratio > 0 && p.Lookback > 0 && p.Margin > 0 && p.Freshness > 0 && p.Timeout > 0 && p.TTL > 0
}
func (p backupSettings) allowed(trigger string, now time.Time) bool {
	if trigger != "scheduled" || !p.Window {
		return true
	}
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return false
	}
	t := now.In(loc).Format("15:04")
	if p.Start > p.End {
		return t >= p.Start || t <= p.End
	}
	return t >= p.Start && t <= p.End
}
func (t backupTarget) due(mode, trigger string, day time.Weekday, ids []string) bool {
	if !t.Enabled || mode == "verify_only" || mode == "critical_only" && t.Tier != "critical" {
		return false
	}
	if len(ids) > 0 {
		return slices.Contains(ids, t.ID)
	}
	if trigger == "manual" {
		return true
	}
	return t.Schedule == "every_run" || t.Schedule == "weekly_sunday" && day == time.Sunday
}

type backupDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func loadSettings(ctx context.Context, c backupDB) (backupSettings, error) {
	var p backupSettings
	err := c.QueryRow(ctx, "SELECT to_jsonb(s) FROM backup_settings s WHERE id=1").Scan(&p)
	return p, err
}

func backupOverview(ctx context.Context, c backupDB, readOnly bool) (map[string]any, error) {
	p, err := loadSettings(ctx, c)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	err = c.QueryRow(ctx, `SELECT jsonb_build_object(
 'settings',to_jsonb(s),
 'remotes',(SELECT jsonb_agg(r ORDER BY r.name) FROM backup_remotes r),
 'targets',coalesce((SELECT jsonb_agg(t ORDER BY t.tier,t.id) FROM backup_targets t),'[]'),
 'sources',coalesce((SELECT jsonb_agg(a ORDER BY a.collector_type) FROM backup_sources a),'[]'),
 'runs', coalesce((SELECT jsonb_agg(x) FROM (SELECT *, finished_at AS ended_at,
 greatest(0,trunc(extract(epoch FROM (coalesce(finished_at,now())-started_at))*1000))::bigint AS duration_ms FROM backup_runs ORDER BY started_at DESC LIMIT 50) x),'[]'),
 'snapshots',coalesce((SELECT jsonb_agg(b ORDER BY created_at DESC) FROM backup_snapshots b JOIN backup_runs r USING(run_id) WHERE r.remote_name=s.active_remote),'[]'),
 'footprint_bytes',m.footprint_bytes,
 'last_deep_verification',(SELECT max(finished_at) FROM backup_runs WHERE remote_name=s.active_remote AND verified AND verify_level='data_subset')
 ) FROM backup_settings s JOIN backup_remotes m ON m.name=s.active_remote`).Scan(&data)
	if err != nil {
		return nil, err
	}
	data["read_only"] = readOnly
	data["next_scheduled_run"] = nil
	if p.Enabled {
		next, e := p.next(time.Now())
		if e != nil {
			return nil, e
		}
		data["next_scheduled_run"] = next
	}
	return data, nil
}

type backupRequest struct {
	Mode string   `json:"mode"`
	IDs  []string `json:"target_ids"`
}

func queueRun(ctx context.Context, tx pgx.Tx, req backupRequest, trigger string, now time.Time) (string, error) {
	p, err := loadSettings(ctx, tx)
	if err != nil {
		return "", err
	}
	if !p.valid() || !slices.Contains([]string{"full", "critical_only", "verify_only"}, req.Mode) {
		return "", errInvalidBackup
	}
	id := strings.ToLower(rand.Text())
	if trigger == "scheduled" {
		if !p.Enabled {
			return "", nil
		}
		minute := now.Truncate(time.Minute)
		next, err := p.next(minute.Add(-time.Minute))
		if err != nil || !next.Equal(minute) {
			return "", err
		}
		id = fmt.Sprintf("schedule-%d", minute.Unix())
	} else if req.Mode == "verify_only" {
		trigger = "verify_only"
	}
	var targets []backupTarget
	if err = tx.QueryRow(ctx, "SELECT coalesce(jsonb_agg(t ORDER BY t.tier,t.id),'[]') FROM backup_targets t").Scan(&targets); err != nil {
		return "", err
	}
	loc, _ := time.LoadLocation(p.Zone)
	var selected []string
	for _, t := range targets {
		if t.due(req.Mode, trigger, now.In(loc).Weekday(), req.IDs) {
			selected = append(selected, t.ID)
		}
	}
	if len(req.IDs) > 0 && len(req.IDs) != len(selected) {
		return "", errInvalidBackup
	}
	if len(selected) == 0 && req.Mode != "verify_only" {
		if trigger == "scheduled" {
			return "", nil
		}
		return "", errInvalidBackup
	}
	status := "running"
	if !p.allowed(trigger, now) {
		status = "deferred_window"
	}
	tag, err := tx.Exec(ctx, `INSERT INTO backup_runs(run_id,trigger,mode,status,remote_name,finished_at)
 VALUES($1,$2,$3,$4,$5,CASE WHEN $4='running' THEN NULL ELSE now() END) ON CONFLICT DO NOTHING`, id, trigger, req.Mode, status, p.Remote)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return "", errBackupBusy
	}
	if status == "running" {
		for _, target := range append(selected, "") {
			if _, err = tx.Exec(ctx, `INSERT INTO backup_tasks(job_name,run_id,target_id) VALUES($1,$2,nullif($3::text,''))`, "backup-"+strings.ToLower(rand.Text()), id, target); err != nil {
				return "", err
			}
		}
	}
	return id, nil
}
