// Types matching the Go API surface.

export interface Overview {
  generatedAt: string;
  readOnly: boolean;
  nodes: NodeSummary[];
  workloads: WorkloadSummary[];
  services: ServiceSummary[];
  automations: AutomationSummary[];
  runtime: RuntimeSummary[];
  warnings: WarningSummary[];
}

export interface NodeSummary {
  name: string;
  ready: boolean;
  version: string;
  arch: string;
  os: string;
  capacity: Record<string, string>;
}

export interface WorkloadSummary {
  kind?: string;
  namespace: string;
  name: string;
  desired: number;
  ready: number;
  available: number;
  updated: number;
  images: string[];
}

export interface ServiceSummary {
  namespace: string;
  name: string;
  type: string;
  clusterIP: string;
  ports: number[];
}

export interface AutomationSummary {
  namespace: string;
  name: string;
  schedule: string;
  suspended: boolean;
  active: number;
  lastScheduleTime?: string;
}

export interface RuntimeSummary {
  namespace: string;
  name: string;
  resourceVersion: string;
  fields: string[];
}

export interface WarningSummary {
  namespace: string;
  message: string;
}

// Control panel types.

export interface ControlCatalog {
  readOnly: boolean;
  mutations: boolean;
  actor: string;
  scopes: ScopeView[];
}

export interface ScopeView {
  name: string;
  title: string;
  help: string;
  section?: 'signal' | 'gateway' | 'watchdog';
  applyMode?: 'hot-reload' | 'rolling-restart';
  aliasSchema?: boolean;
  masked: boolean;
  secret?: SecretRef;
  configMap?: ConfigMapRef;
  fields: FieldView[];
}

export interface FieldView {
  name: string;
  label: string;
  help?: string;
  type: 'enum' | 'text' | 'longtext' | 'number' | 'bool';
  options?: string[];
  unit?: string;
  class?: string;
  default?: any;
  required?: boolean;
  min?: number;
  max?: number;
  step?: number;
}

export interface SecretRef {
  namespace: string;
  name: string;
  key: string;
}

export interface ConfigMapRef {
  namespace: string;
  name: string;
}

export interface ScopeState {
  scope: string;
  masked: boolean;
  secret?: SecretRef;
  readOnly: boolean;
  version: number;
  source: string;
  doc?: Record<string, any> & {
    aliases?: Record<string, AliasDescriptor>;
    router_budget_daily_usd?: number;
    breaker_enabled?: boolean;
    breaker_allowed_fails?: number;
    breaker_cooldown_seconds?: number;
  };
  set?: boolean;
  checksum?: string;
  last4?: string;
  note?: string;
}

export interface AliasDescriptor {
  direction: 'local' | 'cloud' | 'off';
  provider: 'ollama' | 'openrouter' | 'nvidia';
  model: string;
  data_class: 'A' | 'B' | 'C';
  fallback: { enabled: boolean; provider?: string; model?: string };
  budget_daily_usd: number;
}

export interface ControlResult {
  scope: string;
  version?: number;
  applied: boolean;
  auditRows: number;
  rollback?: boolean;
  message?: string;
}

export interface AuditRow {
  id: number;
  ts: string;
  actor: string;
  scope: string;
  field: string;
  before: string;
  after: string;
  reason: string;
}

export interface AuditResponse {
  items: AuditRow[];
}

export interface SignalSender {
  id: string;
  label: string;
  masked: string;
  enabled: boolean;
}

export interface SignalSendersResponse {
  items: SignalSender[];
  readOnly: boolean;
}

export interface SignalAccount {
  id: string;
  masked: string;
  active: boolean;
}

export interface SignalAccountsResponse {
  items: SignalAccount[];
  readOnly: boolean;
}

export interface ProviderStatus {
  state: 'healthy' | 'expired' | 'invalid' | 'rate_limited' | 'provider_error' | 'unreachable' | 'not_configured' | 'unknown';
  checkedAt: string;
  expiresAt?: string;
  limit?: number;
  limitRemaining?: number;
  usageDaily?: number;
  usageWeekly?: number;
  usageMonthly?: number;
  freeTier: boolean;
  message: string;
  activationState?: 'reachable' | 'unreachable' | 'credential_missing' | 'api_error' | 'unavailable';
  activationMessage?: string;
}

export type Severity = 'info' | 'minor' | 'major' | 'critical' | 'cleared';
export type AlarmSeverity = Exclude<Severity, 'cleared'>;
export interface AlarmDiagnostic {
  probable_cause: string;
  trend: string;
  suggested_action: string;
  duration_sec: number;
  flaps_24h: number;
}
export interface WatchdogAlert extends AlarmDiagnostic {
  id: string; rule_id: string; key: string; category: string; domain: string;
  severity: Severity; rule_name: string; subject: string; summary: string; message: string; timestamp: number;
}
export interface WatchdogReading extends AlarmDiagnostic {
  entity: string; value: number | null; display_value: string; source: string;
  status: 'healthy' | 'firing' | 'unavailable' | 'disabled'; severity: AlarmSeverity | '';
  pending: boolean; last_state_change: number; active_conditions: string[];
}
export interface WatchdogCheck extends AlarmDiagnostic {
  rule_id: string; name: string; category: string; domain: string; key: string;
  severity: AlarmSeverity | ''; measured_value: number | null; display_value: string; unit: string;
  status: 'healthy' | 'firing' | 'unavailable' | 'disabled'; message: string; pending: boolean;
  last_state_change: number; updated_at: number; since?: number; readings: WatchdogReading[];
}
export interface RuleCondition {
  id: string; enabled: boolean; severity: AlarmSeverity;
  op: '>' | '<' | 'stalled' | 'pace_low' | 'bool'; threshold: number; label: string; duration_sec?: number;
}
export interface WatchdogRuleConfig {
  id: string; category: 'cudy' | 'sensors' | 'pipeline' | 'cluster' | 'cassetto'; name: string; description: string;
  unit: string; kind: 'numeric' | 'boolean'; enabled: boolean; hysteresis: number;
  duration_sec: number; recovery_sec?: number; cooldown_sec: number; suggested_action: string; conditions: RuleCondition[];
}
export interface KnownDevice { mac: string; name: string; watch_presence: boolean; added_at: number; }
export interface DeviceClient { mac: string; ip: string; hostname: string; mbps: number | null; trusted: boolean; friendly_name: string; connection_label?: string; randomized_mac?: boolean; }
export interface WatchdogPolicy {
  known_devices: Record<string, KnownDevice>;
  alarm_defaults_applied?: boolean;
  schema_version: number; enabled: boolean; recipients: string; notify_severities: Record<Severity, boolean>;
  muted_until: number; ignored_namespaces: string; rules: Record<string, WatchdogRuleConfig>;
}
export interface WatchdogSnapshot {
  alerts: WatchdogAlert[]; checks: WatchdogCheck[]; config: WatchdogPolicy; readOnly: boolean;
}
export interface WatchdogState extends WatchdogSnapshot {
  policy: WatchdogPolicy; version: number; source: string;
  clients: DeviceClient[]; clients_error: string; sampled_at: number;
}

export interface NightWindow {
  enabled: boolean;
  start_time: string;
  end_time: string;
  mode: 'zero_rated' | 'separate_pool';
  night_allowance_bytes?: number;
}

export interface CudyCycle {
  id: string;
  label: string;
  start_ts: number;
  end_ts: number | null;
  timezone: string;
  allowance_bytes: number;
  night_window: NightWindow;
  notes: string;
  used_bytes?: number | null;
  total_wan_bytes?: number | null;
  billable_bytes?: number | null;
  night_bytes?: number | null;
  coverage_pct?: number;
  usage_source?: string;
  closed_used_bytes?: number;
  closed_billable_bytes?: number;
  closed_night_bytes?: number;
  closed_coverage_pct?: number;
  closed_avg_daily_bytes?: number;
  closed_source?: string;
}

export interface CudyCycleLedger {
  version: number;
  active_cycle: CudyCycle | null;
  cycles: CudyCycle[];
}

export type BackupPolicy = {
  enabled: boolean; schedule_cron: string; timezone: string; active_remote: string;
  window_enabled: boolean; window_start: string; window_end: string; bwlimit_kbps: number;
  keep_daily: number; keep_weekly: number; keep_monthly: number;
  verify_every_n_runs: number; verify_subset_percent: number; max_delta_ratio: number;
  min_free_disk_mb: number; delta_lookback: number; freshness_hours: number;
  job_timeout_seconds: number; job_ttl_seconds: number;
};

export type BackupSource = {
  collector_type: string;
  config_json: { claim?: string; paths?: string[] };
};

export type BackupTarget = BackupSource & {
  id: string; name: string; tier: string; schedule_mode: string; enabled: boolean;
  node_pin: string | null; last_raw_bytes: number | null; last_added_bytes: number | null;
  last_status: string | null; last_run_at: string | null;
};

export type BackupRemote = {
  name: string; label: string; rclone_remote: string; enabled: boolean;
  oauth_client_id?: string; last_tested_at?: string; last_test_status?: string;
};

export type BackupOverview = {
  credentials?: { configured: boolean };
  settings: BackupPolicy & { id: number; updated_at: string };
  read_only: boolean; next_scheduled_run: string | null; last_deep_verification: string | null;
  footprint_bytes: number | null; targets: BackupTarget[]; remotes: BackupRemote[]; sources: BackupSource[];
  runs: {
    run_id: string; mode: string; trigger: string; status: string; remote_name: string;
    started_at: string; finished_at: string | null; ended_at: string | null; duration_ms: number; raw_bytes: number; added_bytes: number;
    verify_level: string; verified: boolean; error_message: string | null;
  }[];
  snapshots: {
    snapshot_id: string; target_name: string; target_id: string; created_at: string;
    raw_bytes: number; added_bytes: number; verified: boolean;
  }[];
};

export type CredentialMode = 'google_drive' | 's3' | 'custom_rclone';
export type CredentialStatus = {
  exists: boolean;
  has_rclone_conf: boolean;
  has_restic_password: boolean;
  rclone_conf_checksum: string;
  restic_password_checksum: string;
  checksum: string;
  remote_type: CredentialMode | 'unknown' | '';
};
export type CredentialResult = {
  connected: boolean;
  checksum: string;
  recovery_bundle: string;
  queued?: boolean;
  warning?: string;
};

export interface CassettoPolicy {
  sync_enabled: boolean;
  timezone: string;
  window_start: string;
  window_end: string;
  bwlimit_kbps: number;
  hot_cache_cap_gb: number;
}

export interface CassettoStatus {
  verify_running: boolean;
  last_verify_at: string | null;
  last_verify_status: string;
  last_verify_summary: {
    checked_items: number;
    checked_bytes: number;
    matched_items?: number;
    missing_items: number;
    corrupt_items: number;
    zero_byte_items?: number;
  } | null;
  has_saved_remote: boolean;
  backup_remote_available: boolean;
  backup_remote_type: string;
  reachable: boolean;
  cloud_connected: boolean;
  policy: CassettoPolicy;
  queued: number;
  staged_bytes: number;
  hot_bytes: number;
  pvc_used_pct: number | null;
  last_sync_status: string;
  last_sync_error: string;
  last_sync_started_at: string | null;
  last_sync_finished_at: string | null;
}

export interface JobRecord {
  id: string;
  source: 'backups' | 'cassetto';
  worker?: { name: string; started_at: string; ended_at: string | null; duration_ms: number };
  operation: string;
  trigger: 'manual' | 'scheduled';
  status: 'running' | 'succeeded' | 'partial' | 'failed' | 'cancelled';
  started_at: string;
  ended_at: string | null;
  duration_ms: number;
  size_bytes: number | null;
  summary: string;
  error: string;
}

export interface JobsPage {
  active: JobRecord[];
  history: JobRecord[];
  total: number;
  page: number;
  page_size: number;
  total_pages: number;
  summary: { running: number; succeeded_24h: number; failed_24h: number };
  timezone: string;
  read_only: boolean;
}
