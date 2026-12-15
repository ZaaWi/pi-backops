-- One row per gateway scope (e.g. 'litellm'). payload is the full routing
-- document; version is bumped on every admin edit. The runtime store
-- (gateway_config) is the source of truth for which aliases, keys, budgets
-- and settings are active, beyond the Git bootstrap.
CREATE TABLE IF NOT EXISTS gateway_config (
  scope      TEXT PRIMARY KEY,
  payload    JSONB NOT NULL,
  version    BIGINT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Append-only change log. Every managed runtime change writes exactly one
-- row here. The UI shows the last 50; the table retains all rows.
CREATE TABLE IF NOT EXISTS audit_log (
  id         BIGSERIAL PRIMARY KEY,
  ts         TIMESTAMPTZ NOT NULL DEFAULT now(),
  actor      TEXT NOT NULL DEFAULT 'operator',
  scope      TEXT NOT NULL,
  field      TEXT NOT NULL,
  before_val JSONB,
  after_val  JSONB,
  reason     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_audit_log_ts ON audit_log (ts DESC);
