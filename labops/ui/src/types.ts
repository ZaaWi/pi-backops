type N = number | null;
export type NodeInfo = {
  name: string;
  ready: boolean;
  arch: string;
  os: string;
  version: string;
  capacity: Record<string, string>;
};
type Resource = { used_gib: N; total_gib: N; used_pct: N };
export type Metric = {
  name: string;
  cpu_pct: N;
  load1: N;
  ready: boolean | null;
  ram: Resource;
  disk: Resource;
  disk_delta_24h_bytes: N;
  errors: string[] | null;
};
type Named = { namespace: string; name: string };
export type Workload = Named & {
  kind: string;
  desired: number;
  ready: number;
  available: number;
  updated: number;
  images: string[] | null;
};
export type Service = Named & { type: string; clusterIP: string; ports: number[] | null };
export type Schedule = Named & {
  schedule: string;
  suspended: boolean;
  active: number;
  lastScheduleTime?: string;
};
export type Routes = { items: { metadata: Named; spec: { rules: { host: string }[] | null } }[] | null };
export type Overview = {
  generatedAt: string;
  readOnly: boolean;
  nodes: NodeInfo[];
  workloads: Workload[];
  warnings: { namespace: string; message: string }[];
};
export type Summary = {
  sampled_at: number;
  age_sec: number;
  nodes: Metric[];
  watchdog: {
    counts: Record<string, number>;
    active_alarms: { rule_id: string; entity: string; severity: string; summary: string }[] | null;
  };
  cassetto?: Vault;
};
export type WAN = {
  connected: boolean | null;
  band: N;
  ca_active: boolean | null;
  signal: Record<string, N>;
  age_sec: N;
  quota: { used_gib: N; cap_gib: N; used_pct: N; error?: string };
  error?: string;
};
export type Cycle = {
  id: string;
  label: string;
  start_ts: number;
  end_ts: N;
  allowance_bytes: number;
  night_window: { enabled: boolean; mode: string; start_time: string; end_time: string };
  billable_bytes: N;
  closed_billable_bytes?: N;
  used_bytes: N;
  night_bytes: N;
  closed_night_bytes?: N;
  remaining_bytes: N;
  coverage_pct: number;
  usage_source?: string;
  forecast_status: string;
  recent_24h_pace_bytes_day: N;
  safe_daily_budget_bytes: N;
  days_remaining: number;
};
export type Known = { mac: string; name: string; watch_presence: boolean; added_at: number };
export type Client = {
  mac: string;
  ip: string;
  hostname: string;
  mbps: N;
  connection_label: string;
  randomized_mac: boolean;
};
export type Devices = {
  known_devices: Record<string, Known>;
  clients: Client[];
  clients_error: string;
  version: number;
};
export type Target = {
  id: string;
  name: string;
  tier: string;
  collector_type: string;
  schedule_mode: string;
  enabled: boolean;
  node_pin: string | null;
  config_json: { claim?: string; paths?: string[] };
  last_raw_bytes: N;
  last_added_bytes: N;
};
export type Repository = {
  settings: { active_remote: string };
  remotes: { name: string; rclone_remote: string; last_test_status: string | null }[];
  targets: Target[];
  runs: {
    run_id: string;
    mode: string;
    status: string;
    started_at: string;
    duration_ms: number;
    added_bytes: number;
    error_message: string | null;
  }[];
  snapshots: {
    snapshot_id: string;
    target_id: string;
    created_at: string;
    raw_bytes: number;
    added_bytes: number;
    verified: boolean;
  }[];
  footprint_bytes: N;
  last_deep_verification: string | null;
  next_scheduled_run: string | null;
  read_only: boolean;
};
export type SyncPolicy = {
  sync_enabled: boolean;
  timezone: string;
  window_start: string;
  window_end: string;
  bwlimit_kbps: number;
  hot_cache_cap_gb: number;
};
export type Vault = {
  reachable: boolean;
  cloud_connected: boolean;
  backup_remote_available: boolean;
  has_saved_remote: boolean;
  policy: SyncPolicy;
  staged: number;
  queued: number;
  errors: number;
  syncing: number;
  staged_bytes: number;
  hot_bytes: number;
  pvc_used_pct: N;
  pvc_free_bytes: N;
  last_sync_status: string;
  last_sync_error: string;
  last_verify_at: string | null;
  last_verify_status: string;
  verify_running: boolean;
  last_verify_summary: {
    checked_items: N;
    checked_bytes: N;
    missing_items: N;
    corrupt_items: N;
    matched_items?: N;
  } | null;
};
export type Remote = {
  exists: boolean;
  has_rclone_conf: boolean;
  has_restic_password: boolean;
  checksum: string;
  remote_type: string;
};
export type Account = { id: string; masked: string; active: boolean };
export type Sender = { id: string; masked: string; enabled: boolean; label: string };
export type Webhooks = {
  healthy: boolean;
  callback_configured: boolean;
  stream_available: boolean;
  recent_event_ids: string[] | null;
};
export type Field = {
  name: string;
  label: string;
  type: string;
  help?: string;
  options?: string[];
  min?: number;
  max?: number;
  step?: number;
  unit?: string;
  default?: string | number | boolean;
};
export type Catalog = {
  actor: string;
  readOnly: boolean;
  mutations: boolean;
  scopes: { name: string; fields: Field[] }[];
};
export type State<T> = {
  doc?: T;
  note?: string;
  readOnly: boolean;
  version: number;
  set?: boolean;
  checksum?: string;
  last4?: string;
};
type RouteTarget = { provider: string; model: string };
export type Alias = RouteTarget & {
  direction: string;
  data_class: string;
  fallback?: RouteTarget & { enabled: boolean };
  budget_daily_usd?: number;
};
export type Gateway = {
  aliases: Record<string, Alias>;
  breaker_enabled: boolean;
  breaker_allowed_fails: number;
  breaker_cooldown_seconds: number;
  router_budget_daily_usd?: number;
};
export type Job = {
  id: string;
  source: string;
  operation: string;
  trigger: string;
  status: string;
  started_at: string;
  ended_at: string | null;
  duration_ms: number;
  size_bytes: N;
  summary: string;
  error: string;
  tokens_in?: number;
  tokens_out?: number;
  opencode_session_id?: string;
  execution_mode?: string;
  worker?: { name: string; started_at: string; duration_ms: number };
};
export type Queue = {
  timezone: string;
  active: Job[];
  history: Job[];
  total_pages: number;
  read_only: boolean;
  ai_unavailable?: boolean;
};
export type Rule = {
  id: string;
  category: string;
  name: string;
  description: string;
  unit: string;
  kind: string;
  enabled: boolean;
  hysteresis: number;
  suggested_action: string;
  recovery_sec?: number;
  duration_sec: number;
  cooldown_sec: number;
  conditions: {
    id: string;
    enabled: boolean;
    severity: string;
    op: string;
    threshold: number;
    label: string;
    duration_sec?: number;
  }[];
};
export type Policy = {
  alarm_defaults_applied?: boolean;
  known_devices: Record<string, Known>;
  schema_version: number;
  enabled: boolean;
  recipients: string;
  notify_severities: Record<string, boolean>;
  muted_until: number;
  ignored_namespaces: string;
  rules: Record<string, Rule>;
};
export type Watch = {
  policy: Policy;
  version: number;
  readOnly: boolean;
  checks: {
    rule_id: string;
    display_value: string;
    status: string;
    readings: { entity: string; display_value: string }[];
  }[];
  alerts: { timestamp: number; severity: string; summary: string; rule_name: string }[];
};
export type AuditRow = {
  id: number;
  ts: string;
  actor: string;
  scope: string;
  field: string;
  before: unknown;
  after: unknown;
  reason: string;
};
