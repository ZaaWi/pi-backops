import { useEffect, useState } from 'preact/hooks';
import { api } from './api';
import { backups, backupError, refreshBackups } from './store';
import type { BackupOverview, BackupPolicy, BackupRemote, BackupTarget } from './types';

const schedules = { every_run: 'Every Run', weekly_sunday: 'Weekly Sunday', manual: 'Manual' };
const tabs = ['Operations', 'Backup Targets', 'Remotes & Policy'];
const fields: [keyof BackupPolicy, string][] = [
  ['enabled', 'Scheduled backups'],
  ['schedule_cron', 'Cron expression'],
  ['timezone', 'Time zone'],
  ['window_enabled', 'Enforce upload window'],
  ['window_start', 'Window start'],
  ['window_end', 'Window end'],
  ['bwlimit_kbps', 'Bandwidth (KiB/s)'],
  ['min_free_disk_mb', 'Free disk margin (MiB)'],
  ['keep_daily', 'Keep daily'],
  ['keep_weekly', 'Keep weekly'],
  ['keep_monthly', 'Keep monthly'],
  ['verify_every_n_runs', 'Deep check every N runs'],
  ['verify_subset_percent', 'Deep check subset (%)'],
  ['max_delta_ratio', 'Maximum delta ratio'],
  ['delta_lookback', 'Delta history (runs)'],
  ['job_timeout_seconds', 'Job deadline (seconds)'],
  ['job_ttl_seconds', 'Completed Job TTL (seconds)'],
  ['freshness_hours', 'Freshness limit (hours)'],
];

function size(n: number | null) {
  if (n == null) return '—';
  const power = Math.min(4, Math.floor(Math.log(Math.max(n, 1)) / Math.log(1024)));
  return (
    (n / 1024 ** power).toLocaleString(undefined, { maximumFractionDigits: 1 }) +
    ' ' +
    ['B', 'KiB', 'MiB', 'GiB', 'TiB'][power]
  );
}

function Status({ value }: { value?: string | null }) {
  const tone =
    value === 'succeeded'
      ? 'ok'
      : value === 'failed' || value === 'paused_delta'
        ? 'bad'
        : value
          ? 'warn'
          : 'neutral';
  return <span className={'status-chip ' + tone}>{value?.replaceAll('_', ' ') || 'No runs'}</span>;
}

type Actions = {
  data: BackupOverview;
  locked: boolean;
  change: (path: string, body: Record<string, unknown>, method?: 'POST' | 'PUT') => Promise<boolean>;
};

function Targets({ data, locked, change }: Actions) {
  const [draft, edit] = useState<BackupTarget | null>(null);
  function save(t: BackupTarget) {
    const { name, tier, enabled, schedule_mode, node_pin, collector_type, config_json } = t;
    return change('targets/' + t.id, {
      name,
      tier,
      enabled,
      schedule_mode,
      node_pin,
      collector_type,
      config_json,
    });
  }
  return (
    <section className="panel">
      <header className="panel-header">
        <h2 className="panel-title">Backup Targets</h2>
        <span className="section-count">{data.targets.filter((t) => t.enabled).length} enabled</span>
      </header>
      <div className="panel-body">
        <table>
          <thead>
            <tr>
              {['Target', 'Tier', 'Node pin', 'Schedule', 'Raw / added', 'Last result', 'Enabled', 'Actions'].map(
                (h) => (
                  <th>{h}</th>
                ),
              )}
            </tr>
          </thead>
          <tbody>
            {data.targets.map((t) => (
              <tr key={t.id}>
                <td className="primary-cell">
                  {t.name}
                  <small className="secondary-cell">{t.collector_type}</small>
                </td>
                <td>
                  <span className="lock-chip">{t.tier}</span>
                </td>
                <td>{t.node_pin || 'Any'}</td>
                <td>
                  <select
                    aria-label={t.name + ' schedule'}
                    disabled={locked || !!draft}
                    value={t.schedule_mode}
                    onChange={(e) => void save({ ...t, schedule_mode: e.currentTarget.value })}
                  >
                    {Object.entries(schedules).map(([v, label]) => (
                      <option value={v}>{label}</option>
                    ))}
                  </select>
                </td>
                <td>
                  {size(t.last_raw_bytes)} / {size(t.last_added_bytes)}
                </td>
                <td>
                  <Status value={t.last_status} />
                </td>
                <td>
                  <input
                    type="checkbox"
                    aria-label={'Enable ' + t.name}
                    checked={t.enabled}
                    disabled={locked || !!draft}
                    onChange={() => void save({ ...t, enabled: !t.enabled })}
                  />
                </td>
                <td>
                  <div className="backup-actions">
                    <button type="button" className="btn-link" disabled={locked} onClick={() => edit(t)}>
                      Edit
                    </button>
                    <button
                      type="button"
                      className="btn-link"
                      disabled={locked || !t.enabled}
                      onClick={() => void change('run', { mode: 'full', target_ids: [t.id] }, 'POST')}
                    >
                      Run
                    </button>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {draft && (
        <div className="backup-fields">
          <label>
            Name
            <input value={draft.name} onInput={(e) => edit({ ...draft, name: e.currentTarget.value })} />
          </label>
          <label>
            Tier
            <select value={draft.tier} onChange={(e) => edit({ ...draft, tier: e.currentTarget.value })}>
              <option value="critical">Critical</option>
              <option value="telemetry">Telemetry</option>
            </select>
          </label>
          <label>
            Node pin
            <input
              value={draft.node_pin || ''}
              onInput={(e) => edit({ ...draft, node_pin: e.currentTarget.value || null })}
            />
          </label>
          <label>
            Collector and source
            <select
              value={data.sources.findIndex(
                (s) =>
                  s.collector_type === draft.collector_type && s.config_json.claim === draft.config_json.claim,
              )}
              onChange={(e) => edit({ ...draft, ...data.sources[Number(e.currentTarget.value)] })}
            >
              {data.sources.map((s, i) => (
                <option value={i}>
                  {s.collector_type} {s.config_json.claim}
                </option>
              ))}
            </select>
          </label>
          <div className="backup-actions">
            <button
              type="button"
              className="btn primary"
              disabled={locked}
              onClick={async () => {
                if (await save(draft)) edit(null);
              }}
            >
              Save target
            </button>
            <button type="button" className="btn" onClick={() => edit(null)}>
              Cancel
            </button>
          </div>
        </div>
      )}
    </section>
  );
}

function Remote({ remote, locked, change, data }: Actions & { remote?: BackupRemote }) {
  const [m, set] = useState<BackupRemote>(remote || { name: '', label: '', rclone_remote: '', enabled: true });
  const { name, label, rclone_remote, enabled } = m;
  return (
    <div className="backup-fields">
      <label>
        Remote ID
        <input
          disabled={!!remote || locked}
          value={name}
          onInput={(e) => set({ ...m, name: e.currentTarget.value })}
        />
      </label>
      <label>
        Label
        <input disabled={locked} value={label} onInput={(e) => set({ ...m, label: e.currentTarget.value })} />
      </label>
      <label>
        rclone remote
        <input
          disabled={locked}
          value={rclone_remote}
          onInput={(e) => set({ ...m, rclone_remote: e.currentTarget.value })}
        />
      </label>
      <label className="toggle-row">
        <input
          type="checkbox"
          checked={enabled}
          disabled={locked || name === data.settings.active_remote}
          onChange={() => set({ ...m, enabled: !enabled })}
        />
        Enabled
      </label>
      <button
        type="button"
        className="btn"
        disabled={locked || !name || !label || !rclone_remote}
        onClick={() => void change('remotes/' + encodeURIComponent(name), { label, rclone_remote, enabled })}
      >
        Save remote
      </button>
      {remote && (
        <div>
          <button
            type="button"
            className="btn btn-sm"
            disabled={locked || rclone_remote !== remote.rclone_remote}
            onClick={() => void change('remotes/' + name + '/test', {}, 'POST')}
          >
            Test Remote Connection
          </button>
          <small className="secondary-cell">
            {remote.last_test_status || 'Untested'}{' '}
            {remote.last_tested_at && new Date(remote.last_tested_at).toLocaleString()}
          </small>
        </div>
      )}
    </div>
  );
}

function Policy(props: Actions) {
  const { data, locked, change } = props;
  const { id, updated_at, ...settings } = data.settings;
  const [p, set] = useState<BackupPolicy>(settings);
  return (
    <>
      <section className="panel">
        <header className="panel-header">
          <h2 className="panel-title">Remotes</h2>
          <span className="section-count">Credentials managed in Kubernetes</span>
        </header>
        {data.remotes.map((m) => (
          <Remote key={m.name} remote={m} {...props} />
        ))}
        <details className="backup-detail">
          <summary>Add remote</summary>
          <Remote key={data.remotes.length} {...props} />
        </details>
      </section>
      <section className="panel">
        <header className="panel-header">
          <h2 className="panel-title">Backup policy</h2>
          <button
            type="button"
            className="btn primary"
            disabled={locked}
            onClick={() => void change('settings', p)}
          >
            Save policy
          </button>
        </header>
        <div className="backup-fields">
          <label>
            Active remote
            <select
              disabled={locked}
              value={p.active_remote}
              onChange={(e) => set({ ...p, active_remote: e.currentTarget.value })}
            >
              {data.remotes
                .filter((m) => m.enabled)
                .map((m) => (
                  <option value={m.name}>{m.label}</option>
                ))}
            </select>
          </label>
          {fields.map(([key, title]) => {
            const value = p[key];
            if (typeof value === 'boolean')
              return (
                <label className="toggle-row">
                  <input
                    disabled={locked}
                    type="checkbox"
                    checked={value}
                    onChange={() => set({ ...p, [key]: !value })}
                  />
                  {title}
                </label>
              );
            const numeric = typeof value === 'number';
            return (
              <label>
                {title}
                <input
                  disabled={locked}
                  type={numeric ? 'number' : key.startsWith('window_') ? 'time' : 'text'}
                  step={key === 'max_delta_ratio' ? 'any' : undefined}
                  value={value}
                  onInput={(e) =>
                    set({ ...p, [key]: numeric ? e.currentTarget.valueAsNumber : e.currentTarget.value })
                  }
                />
              </label>
            );
          })}
        </div>
      </section>
    </>
  );
}

function Operations({ data, locked, change }: Actions) {
  const [filter, setFilter] = useState('');
  const [copy, setCopy] = useState('');
  const zone = data.settings.timezone;
  const date = (s?: string | null) =>
    s ? new Date(s).toLocaleString(undefined, { timeZone: zone, dateStyle: 'medium', timeStyle: 'short' }) : '—';
  const last = data.runs[0];
  const remote = data.remotes.find((m) => m.name === data.settings.active_remote)!;
  const snapshots = data.snapshots.filter((s) => !filter || s.target_id === filter);
  const total = data.snapshots.reduce((sum, s) => sum + s.raw_bytes, 0);
  const ratio = data.footprint_bytes
    ? (total / data.footprint_bytes).toFixed(2) + '× logical / stored'
    : 'No measurements';
  async function restore(id: string) {
    if (!/^[a-f0-9]{64}$/.test(id) || !/^[A-Za-z0-9_:/-]+$/.test(remote.rclone_remote)) return;
    const command =
      "restic -r 'rclone:" + remote.rclone_remote + "' restore " + id + ' --target ./restore-' + id.slice(0, 8);
    try {
      await navigator.clipboard.writeText(command);
      setCopy('Copied restore command for ' + id.slice(0, 8));
    } catch {
      setCopy(command);
    }
  }
  return (
    <>
      <div className="stats">
        {[
          ['Last Run Status', <Status value={last?.status} />, date(last?.finished_at || last?.started_at)],
          ['Next Scheduled Run', data.settings.enabled ? date(data.next_scheduled_run) : 'Disabled', zone],
          ['Cloud Footprint', size(data.footprint_bytes), ratio],
          ['Last Deep Verification', date(data.last_deep_verification), remote.label],
        ].map(([label, value, note]) => (
          <article className="stat-card">
            <div className="stat-label">{label}</div>
            <div className="stat-value">{value}</div>
            <div className="stat-note">{note}</div>
          </article>
        ))}
      </div>
      <div className="backup-actions">
        {[
          ['full', 'Run Full Backup'],
          ['critical_only', 'Run Critical Only'],
          ['verify_only', 'Verify Repository'],
        ].map(([mode, title]) => (
          <button
            type="button"
            className={'btn ' + (mode === 'full' ? 'primary' : '')}
            disabled={locked}
            onClick={() => void change('run', { mode }, 'POST')}
          >
            {title}
          </button>
        ))}
      </div>
      <section className="panel">
        <header className="panel-header">
          <h2 className="panel-title">Run History</h2>
          <span className="section-count">{zone}</span>
        </header>
        <div className="panel-body">
          {data.runs.length ? (
            <table>
              <thead>
                <tr>
                  {['Started', 'Mode', 'Remote', 'Status', 'Raw', 'Added', 'Verification'].map((h) => (
                    <th>{h}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {data.runs.map((r) => (
                  <tr key={r.run_id}>
                    <td>
                      {date(r.started_at)}
                      <small className="secondary-cell">{r.trigger}</small>
                    </td>
                    <td>{r.mode.replaceAll('_', ' ')}</td>
                    <td>{r.remote_name}</td>
                    <td>
                      <Status value={r.status} />
                      <small className="secondary-cell">{r.error_message}</small>
                    </td>
                    <td>{size(r.raw_bytes)}</td>
                    <td>{size(r.added_bytes)}</td>
                    <td>{r.verified ? r.verify_level.replaceAll('_', ' ') : '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <p className="empty">No runs recorded.</p>
          )}
        </div>
      </section>
      <section className="panel">
        <header className="panel-header">
          <h2 className="panel-title">Snapshot Browser · {remote.label}</h2>
          <select aria-label="Filter snapshots" value={filter} onChange={(e) => setFilter(e.currentTarget.value)}>
            <option value="">All targets</option>
            {data.targets.map((t) => (
              <option value={t.id}>{t.name}</option>
            ))}
          </select>
        </header>
        <div className="panel-body">
          <div role="status" className="backup-notice">
            {copy}
          </div>
          {snapshots.length ? (
            <table>
              <thead>
                <tr>
                  {['Created', 'Target', 'Snapshot', 'Raw', 'Added', 'Recovery'].map((h) => (
                    <th>{h}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {snapshots.map((s) => (
                  <tr key={s.snapshot_id}>
                    <td>{date(s.created_at)}</td>
                    <td>{s.target_name}</td>
                    <td>
                      <code>{s.snapshot_id.slice(0, 8)}</code>
                    </td>
                    <td>{size(s.raw_bytes)}</td>
                    <td>{size(s.added_bytes)}</td>
                    <td>
                      <button type="button" className="btn btn-sm" onClick={() => void restore(s.snapshot_id)}>
                        Copy restore command
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <p className="empty">No snapshots for this selection.</p>
          )}
        </div>
      </section>
    </>
  );
}

export function Backups() {
  const [tab, select] = useState(0);
  const [busy, setBusy] = useState(false);
  const [notice, notify] = useState('');
  useEffect(() => {
    void refreshBackups();
    const timer = window.setInterval(refreshBackups, 15000);
    return () => window.clearInterval(timer);
  }, []);
  const data = backups.value;
  if (!data) return <p role="status">{backupError.value || 'Loading backups…'}</p>;
  const actions: Actions = {
    data,
    locked: busy || data.read_only || !!backupError.value || data.runs[0]?.status === 'running',
    async change(path, body, method = 'PUT') {
      setBusy(true);
      try {
        const response = await api.changeBackup(path, body, method);
        notify(
          path === 'run'
            ? 'Queued run ' + response.result
            : method === 'POST'
              ? 'Connection test queued'
              : 'Changes saved',
        );
        await refreshBackups();
        return true;
      } catch (error) {
        notify(String(error));
        return false;
      } finally {
        setBusy(false);
      }
    },
  };
  return (
    <div className="backups">
      <div className="backup-tabs backup-actions">
        {tabs.map((label, i) => (
          <button
            type="button"
            className="btn"
            aria-pressed={tab === i}
            onClick={() => {
              select(i);
              notify('');
            }}
          >
            {label}
          </button>
        ))}
      </div>
      <div role="status" className={'backup-notice ' + (backupError.value ? 'backup-error' : '')}>
        {backupError.value || notice}
      </div>
      {tab === 0 ? (
        <Operations {...actions} />
      ) : tab === 1 ? (
        <Targets {...actions} />
      ) : (
        <Policy key={data.settings.updated_at} {...actions} />
      )}
    </div>
  );
}
