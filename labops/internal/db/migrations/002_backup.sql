CREATE TABLE IF NOT EXISTS backup_remotes (
  name text PRIMARY KEY, label text NOT NULL, rclone_remote text NOT NULL UNIQUE,
  secret_name text NOT NULL DEFAULT 'backup-credentials' CHECK (secret_name='backup-credentials'),
  enabled boolean NOT NULL DEFAULT true, is_primary boolean NOT NULL DEFAULT false,
  last_tested_at timestamptz, last_test_status text, footprint_bytes bigint
);
INSERT INTO backup_remotes(name,label,rclone_remote,is_primary)
  VALUES ('primary','Primary Cloud Remote','primary-crypt:',true) ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS backup_settings (
  id integer PRIMARY KEY CHECK (id=1) DEFAULT 1,
  enabled boolean NOT NULL DEFAULT true,
  schedule_cron text NOT NULL DEFAULT '30 2 * * *',
  timezone text NOT NULL DEFAULT 'Africa/Tripoli',
  window_enabled boolean NOT NULL DEFAULT true,
  window_start text NOT NULL DEFAULT '02:05', window_end text NOT NULL DEFAULT '05:30',
  bwlimit_kbps integer NOT NULL DEFAULT 1500 CHECK (bwlimit_kbps>0),
  keep_daily integer NOT NULL DEFAULT 14 CHECK (keep_daily>=0),
  keep_weekly integer NOT NULL DEFAULT 8 CHECK (keep_weekly>=0),
  keep_monthly integer NOT NULL DEFAULT 6 CHECK (keep_monthly>=0),
  CHECK (greatest(keep_daily,keep_weekly,keep_monthly)>0),
  verify_every_n_runs integer NOT NULL DEFAULT 7 CHECK (verify_every_n_runs>0),
  verify_subset_percent integer NOT NULL DEFAULT 5 CHECK (verify_subset_percent BETWEEN 1 AND 100),
  max_delta_ratio double precision NOT NULL DEFAULT 3.0 CHECK (max_delta_ratio>0),
  delta_lookback integer NOT NULL DEFAULT 7 CHECK (delta_lookback>0),
  min_free_disk_mb integer NOT NULL DEFAULT 2048 CHECK (min_free_disk_mb>0),
  freshness_hours integer NOT NULL DEFAULT 36 CHECK (freshness_hours>0),
  job_timeout_seconds integer NOT NULL DEFAULT 86400 CHECK (job_timeout_seconds>0),
  job_ttl_seconds integer NOT NULL DEFAULT 3600 CHECK (job_ttl_seconds>0),
  active_remote text NOT NULL DEFAULT 'primary' REFERENCES backup_remotes(name),
  updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO backup_settings(timezone) VALUES(current_setting('labops.timezone')) ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS backup_targets (
  id text PRIMARY KEY, name text NOT NULL, tier text NOT NULL CHECK (tier IN ('critical','telemetry')),
  collector_type text NOT NULL CHECK (collector_type IN ('postgres','k3s_state','sealed_secrets','sqlite_bundle','prometheus_tsdb','host_bundle')),
  schedule_mode text NOT NULL CHECK (schedule_mode IN ('every_run','weekly_sunday','manual')),
  enabled boolean NOT NULL DEFAULT true, node_pin text, config_json jsonb NOT NULL DEFAULT '{}',
  last_run_at timestamptz, last_status text, last_raw_bytes bigint, last_added_bytes bigint
);
INSERT INTO backup_targets(id,name,tier,collector_type,schedule_mode,node_pin,config_json)
SELECT id,name,tier,collector,mode,pin,config::jsonb FROM (VALUES
  ('postgres-cluster','PostgreSQL cluster','critical','postgres','every_run',NULL,'{}'),
  ('k3s-control-plane','K3s control plane','critical','k3s_state','every_run',NULL,'{"claim":"backup-k3s","paths":["db/state.db","token","cred/encryption-config.json"]}'),
  ('sealed-secrets-keys','Sealed Secrets keys','critical','sealed_secrets','every_run',NULL,'{}'),
  ('signal-cli-state','Signal CLI','critical','sqlite_bundle','every_run',NULL,'{"claim":"signal-cli-data"}'),
  ('grafana-state','Grafana','critical','sqlite_bundle','every_run',NULL,'{"claim":"backup-grafana"}'),
  ('opencode-state','OpenCode','critical','sqlite_bundle','every_run',NULL,'{"claim":"backup-opencode"}'),
  ('host-configs-pki','Host configuration and PKI','critical','host_bundle','every_run',NULL,'{"claim":"backup-host","paths":["rancher/k3s","ssl"]}'),
  ('prometheus-tsdb','Prometheus TSDB','telemetry','prometheus_tsdb','weekly_sunday',NULL,'{"claim":"backup-tsdb"}')
) AS seeds(id,name,tier,collector,mode,pin,config)
WHERE NOT EXISTS (SELECT FROM backup_targets) ON CONFLICT DO NOTHING;

-- Only a database administrator may authorize a new mount or path.
CREATE TABLE IF NOT EXISTS backup_sources (collector_type text NOT NULL, config_json jsonb NOT NULL, PRIMARY KEY(collector_type,config_json));
INSERT INTO backup_sources SELECT DISTINCT collector_type,config_json FROM backup_targets ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS backup_runs (
  run_id text PRIMARY KEY, trigger text NOT NULL CHECK (trigger IN ('scheduled','manual','verify_only')),
  mode text NOT NULL CHECK (mode IN ('full','critical_only','verify_only')),
  status text NOT NULL CHECK (status IN ('running','succeeded','partial','deferred_window','paused_delta','failed')),
  remote_name text NOT NULL REFERENCES backup_remotes(name),
  started_at timestamptz NOT NULL DEFAULT now(), finished_at timestamptz,
  raw_bytes bigint NOT NULL DEFAULT 0, added_bytes bigint NOT NULL DEFAULT 0,
  verify_level text NOT NULL DEFAULT 'none' CHECK (verify_level IN ('metadata','data_subset','none')),
  verified boolean NOT NULL DEFAULT false, error_message text
);
CREATE UNIQUE INDEX IF NOT EXISTS backup_single_flight ON backup_runs(status) WHERE status='running';
CREATE INDEX IF NOT EXISTS backup_finished ON backup_runs(finished_at DESC);
CREATE TABLE IF NOT EXISTS backup_snapshots (
  snapshot_id text PRIMARY KEY, run_id text NOT NULL REFERENCES backup_runs(run_id),
  target_id text NOT NULL, target_name text NOT NULL, created_at timestamptz NOT NULL,
  raw_bytes bigint NOT NULL, added_bytes bigint NOT NULL, tags jsonb NOT NULL, verified boolean NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS backup_history ON backup_snapshots(target_id,created_at DESC);
-- Keep deltas independently of repository pruning. A null target denotes finalization or a probe.
CREATE TABLE IF NOT EXISTS backup_tasks (
  job_name text PRIMARY KEY, run_id text REFERENCES backup_runs(run_id), target_id text REFERENCES backup_targets(id),
  probe text REFERENCES backup_remotes(name), seq integer GENERATED ALWAYS AS IDENTITY,
  status text NOT NULL DEFAULT 'pending', added_bytes bigint, created_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((run_id IS NULL) <> (probe IS NULL))
);
ALTER TABLE backup_tasks ADD COLUMN IF NOT EXISTS init_repo boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS backup_queue ON backup_tasks(seq) WHERE status='pending';
ALTER TABLE backup_tasks ADD COLUMN IF NOT EXISTS ended_at timestamptz;
DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid='backup_runs'::regclass
      AND conname='backup_runs_status_check' AND pg_get_constraintdef(oid) LIKE '%cancelled%') THEN
    ALTER TABLE backup_runs DROP CONSTRAINT IF EXISTS backup_runs_status_check;
    ALTER TABLE backup_runs ADD CONSTRAINT backup_runs_status_check CHECK
      (status IN ('running','succeeded','partial','deferred_window','paused_delta','failed','cancelled'));
  END IF;
END $$;

CREATE TABLE IF NOT EXISTS cassetto_job_runs (
  id text PRIMARY KEY, operation text NOT NULL, trigger text NOT NULL,
  status text NOT NULL DEFAULT 'running', started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  ended_at timestamptz, sync_start timestamptz UNIQUE,
  summary text NOT NULL DEFAULT '', error text NOT NULL DEFAULT '',
  initial_items bigint, initial_bytes bigint,
  CHECK ((status='running') = (ended_at IS NULL))
);
ALTER TABLE cassetto_job_runs
  ADD COLUMN IF NOT EXISTS size_bytes bigint,
  ADD COLUMN IF NOT EXISTS items_count bigint;
