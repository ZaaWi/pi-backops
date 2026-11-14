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

export interface WatchdogAlert {
  id: string;
  rule_id: string;
  key: string;
  domain: string;
  severity: Severity;
  subject: string;
  message: string;
  timestamp: number;
}
export interface WatchdogCheck {
  rule_id: string;
  name: string;
  severity: Severity;
  measured_value: number | null;
  pending: boolean;
  last_state_change: number;
  key: string;
  domain: string;
  status: 'healthy' | 'pending' | 'firing' | 'unknown' | 'disabled';
  message: string;
  since?: number;
  updated_at: number;
}
export interface WatchdogSnapshot {
  alerts: WatchdogAlert[];
  checks: WatchdogCheck[];
  config: WatchdogPolicy;
  readOnly: boolean;
}

export type Severity = 'critical' | 'warning' | 'info';
export interface WatchdogRuleConfig {
  id: string;
  category: 'cudy' | 'sensors' | 'cluster';
  name: string;
  description: string;
  enabled: boolean;
  severity: Severity;
  threshold: number;
  duration_sec: number;
  cooldown_sec: number;
}
export interface WatchdogPolicy {
  schema_version: number;
  enabled: boolean;
  recipients: string;
  notify_min_severity: Severity;
  muted_until: number;
  ignored_namespaces: string;
  rules: Record<string, WatchdogRuleConfig>;
}
export interface WatchdogState extends WatchdogSnapshot {
  policy: WatchdogPolicy;
  version: number;
  source: string;
}
