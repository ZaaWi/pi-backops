import { useEffect, useRef, useState } from 'preact/hooks';
import { api, auditReasonLength } from './api';
import { backups, backupError, refreshBackups } from './store';
import type {
  BackupOverview,
  BackupPolicy,
  BackupRemote,
  BackupTarget,
  CredentialStatus,
  CredentialMode,
  CassettoPolicy,
  CassettoStatus,
} from './types';

const schedules = { every_run: 'Every Run', weekly_sunday: 'Weekly Sunday', manual: 'Manual' };
const tabs = ['Operations', 'Backup Targets', 'Remotes & Policy', 'Cassetto'];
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
              {[
                'Target',
                'Tier',
                'Node pin',
                'Schedule',
                'Raw / added',
                'Last result',
                'Enabled',
                'Actions',
              ].map((h) => (
                <th>{h}</th>
              ))}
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
                  s.collector_type === draft.collector_type &&
                  s.config_json.claim === draft.config_json.claim,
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
  const [m, set] = useState<BackupRemote>(
    remote || { name: '', label: '', rclone_remote: '', enabled: true },
  );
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

const modes = {
  google_drive: 'Google Drive',
  s3: 'S3 / R2 / Backblaze',
  custom_rclone: 'Custom rclone.conf',
};

const driveRedirect = 'http://127.0.0.1:53682/';

function ConnectRemote({
  data,
  locked,
  vault,
}: Actions & { vault?: { close: () => void; refresh: () => void } }) {
  const filename = vault ? 'cassetto-recovery.txt' : 'backup-recovery.txt';
  const folder = vault ? 'dimora-cassetto' : 'backops-restic';
  const [status, setStatus] = useState<CredentialStatus>();
  const [mode, setMode] = useState<CredentialMode>('google_drive');
  const [values, edit] = useState<Record<string, string>>({});
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [message, notify] = useState('');
  const [error, fail] = useState('');
  const [bundle, setBundle] = useState('');
  const active = data.remotes.find((m) => m.name === data.settings.active_remote);
  const clientID = values.client_id ?? active?.oauth_client_id ?? '';
  const driveReady = clientID.trim() && values.client_secret?.trim();
  const configured = status?.has_rclone_conf && status.has_restic_password;
  const disabled = locked || busy || (!vault && (!status || active?.last_test_status === 'queued'));
  const validReason = !!vault || auditReasonLength(reason) >= 4;
  const complete =
    mode === 's3'
      ? ['endpoint', 'bucket', 'region', 'access_key_id', 'secret_access_key'].every((k) => values[k]?.trim())
      : mode === 'google_drive'
        ? driveReady && values.auth_code?.trim()
        : values.rclone_conf?.trim() && (!vault || values.rclone_remote?.trim());

  async function refresh() {
    try {
      setStatus(await api.credentialStatus());
    } catch (e) {
      setStatus(undefined);
      fail(String(e));
    }
  }
  useEffect(() => {
    if (!vault && !data.read_only) void refresh();
  }, [data.read_only]);

  useEffect(() => {
    if (!busy && !bundle) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    const guardNavigation = (event: MouseEvent) => {
      if (
        !(event.target instanceof Element) ||
        !event.target.closest('a[href^="#/"], .backups > .backup-tabs button')
      )
        return;
      if (busy || !window.confirm('Leave this page and discard the one-time recovery download?')) {
        event.preventDefault();
        event.stopPropagation();
      }
    };
    window.addEventListener('beforeunload', warn);
    document.addEventListener('click', guardNavigation, true);
    return () => {
      window.removeEventListener('beforeunload', warn);
      document.removeEventListener('click', guardNavigation, true);
    };
  }, [busy, bundle]);

  function field(key: string, label: string, secret = false, placeholder = '') {
    return (
      <label key={key}>
        {label}
        <input
          type={secret ? 'password' : 'text'}
          autoComplete="off"
          spellcheck={false}
          value={key === 'client_id' ? clientID : values[key] || ''}
          placeholder={placeholder}
          onInput={(e) => edit({ ...values, [key]: e.currentTarget.value })}
        />
      </label>
    );
  }
  async function signIn() {
    fail('');
    const tab = window.open('about:blank', '_blank');
    if (!tab) {
      fail('Allow a new tab for Google sign-in.');
      return;
    }
    tab.opener = null;
    setBusy(true);
    try {
      const { url } = await api.googleSignIn(clientID.trim(), values.client_secret.trim());
      if (new URL(url).origin !== 'https://accounts.google.com') throw new Error('Invalid sign-in URL');
      tab.location.replace(url);
      notify('Complete consent, then copy the code from the address bar within 10 minutes.');
    } catch (e) {
      tab.close();
      fail(String(e));
    } finally {
      setBusy(false);
    }
  }
  async function submit(test: boolean) {
    if (
      vault &&
      !window.confirm(
        'Create a new encrypted vault? New keys cannot read existing cloud files. To reuse saved keys, cancel and choose Resume.',
      )
    )
      return;
    if (
      !test &&
      status?.exists &&
      !window.confirm(
        'Replace the shared backup credentials? Existing backups require the original recovery bundle.',
      )
    )
      return;
    setBusy(true);
    fail('');
    notify('');
    try {
      if (test) {
        await api.testRepository(reason);
        notify('Repository test and initialization queued.');
      } else {
        const payload = { ...values };
        if (mode === 'google_drive') {
          payload.client_id = clientID.trim();
          payload.client_secret = payload.client_secret.trim();
          const code = payload.auth_code.trim();
          payload.auth_code = code.startsWith('http://')
            ? new URL(code).searchParams.get('code') || ''
            : decodeURIComponent(code);
          if (!payload.auth_code) throw new Error('Enter the authorization code from Google.');
        }
        if (vault) {
          const result = await api.connectCassetto({ mode, ...payload });
          setBundle(result.recovery_bundle);
          edit({});
          notify('Cassetto connected. Download your recovery key before closing.');
          vault.refresh();
          return;
        }
        const result = await api.connectRemote({
          mode,
          ...payload,
          reason,
          init_repo: true,
          replace_checksum: status?.checksum,
        });
        setBundle(result.recovery_bundle);
        edit({});
        notify(result.warning || 'Credentials saved. Repository test and initialization queued.');
      }
      setReason('');
      await Promise.all([refresh(), refreshBackups()]);
    } catch (e) {
      fail(String(e));
    } finally {
      setBusy(false);
    }
  }
  function download() {
    const link = document.createElement('a');
    link.href = URL.createObjectURL(new Blob([bundle], { type: 'text/plain;charset=utf-8' }));
    link.download = filename;
    link.click();
    window.setTimeout(() => URL.revokeObjectURL(link.href), 1000);
    setBundle('');
    vault?.close();
  }
  return (
    <section className="panel connect-cloud">
      <header className="panel-header">
        <h2 className="panel-title">Connect Cloud Storage</h2>
        {vault ? (
          <button type="button" className="btn" disabled={busy || !!bundle} onClick={vault.close}>
            Close
          </button>
        ) : (
          <div className="backup-actions">
            <span className={'status-chip ' + (configured ? 'ok' : 'neutral')}>
              {data.read_only
                ? 'Read-only'
                : !status
                  ? error
                    ? 'Unavailable'
                    : 'Checking…'
                  : configured
                    ? 'Configured'
                    : status.exists
                      ? 'Incomplete'
                      : 'Not configured'}
            </span>
            {status?.exists && (
              <code>
                {status.remote_type && status.remote_type !== 'unknown'
                  ? modes[status.remote_type]
                  : 'Unknown'}{' '}
                · {status.checksum}
              </code>
            )}
          </div>
        )}
      </header>
      <div className="cloud-body">
        {vault ? (
          <p>
            Use a new folder on a provider with checksum support. LabOps wraps it in rclone crypt and offers
            the keys once. You can reuse your Google Desktop client.
          </p>
        ) : (
          <div className="backup-actions">
            <strong>{active?.label}</strong>
            <span>Repository test · {active?.last_test_status || 'Untested'}</span>
            <button
              type="button"
              className="btn btn-sm"
              disabled={busy || data.read_only}
              onClick={() => {
                fail('');
                void refresh();
                void refreshBackups();
              }}
            >
              Refresh status
            </button>
          </div>
        )}
        {error && (
          <p role="alert" className="backup-error">
            {error}
          </p>
        )}
        {message && (
          <p role="status" className="backup-notice">
            {message}
          </p>
        )}
        {bundle ? (
          <div className="bundle-download">
            <strong>Save your recovery bundle now</strong>
            <p>
              This one-time file contains credentials and encryption keys. Save it in a password manager and
              remove the local copy.
            </p>
            <div className="backup-actions">
              <button type="button" className="btn primary" onClick={download}>
                Download Recovery Bundle ({filename})
              </button>
              <button
                type="button"
                className="btn"
                onClick={() => {
                  if (window.confirm('Discard the only download?')) {
                    setBundle('');
                    vault?.close();
                  }
                }}
              >
                Dismiss
              </button>
            </div>
          </div>
        ) : (
          !data.read_only && (
            <>
              <fieldset disabled={disabled}>
                {!vault && (
                  <div className="backup-fields">
                    <label>
                      Audit Reason
                      <input
                        autoComplete="off"
                        placeholder="At least 4 characters, no secrets"
                        value={reason}
                        onInput={(e) => setReason(e.currentTarget.value)}
                      />
                    </label>
                    <button
                      type="button"
                      className="btn"
                      disabled={!configured || !validReason}
                      onClick={() => void submit(true)}
                    >
                      Test Connection &amp; Init Repo
                    </button>
                  </div>
                )}
                <div className="backup-tabs backup-actions">
                  {(Object.keys(modes) as CredentialMode[]).map((key) => (
                    <button
                      type="button"
                      className="btn"
                      aria-pressed={mode === key}
                      onClick={() => {
                        if (mode !== key) {
                          setMode(key);
                          edit({});
                          fail('');
                          notify('');
                        }
                      }}
                    >
                      {modes[key]}
                    </button>
                  ))}
                </div>
                {status?.exists && (
                  <p>
                    Connecting replaces the shared credentials. Use the original configuration and passphrase
                    to reconnect an existing repository.
                  </p>
                )}
                {mode === 'google_drive' && (
                  <>
                    <ol>
                      {!vault && (
                        <>
                          <li>
                            In{' '}
                            <a href="https://console.cloud.google.com/" target="_blank" rel="noreferrer">
                              Google Cloud Console
                            </a>
                            , enable <strong>Google Drive API</strong>. Set the OAuth consent screen to{' '}
                            <strong>External</strong> (Testing) and add your Google account under{' '}
                            <strong>Test users</strong>.
                          </li>
                          <li>
                            Create an <strong>OAuth client ID</strong> for a <strong>Desktop app</strong>.
                            Desktop clients allow this loopback redirect automatically. If prompted, register
                            it exactly as shown.
                          </li>
                        </>
                      )}
                      <li>
                        Enter your Client ID and Client Secret, then click{' '}
                        <strong>Open Google Sign-In</strong>. Paste the code or redirect URL and click{' '}
                        <strong>{vault ? 'Connect Cassetto' : 'Connect & Initialize Repository'}</strong>.
                      </li>
                    </ol>
                    <div className="backup-actions">
                      <label>
                        Redirect URI
                        <input readOnly value={driveRedirect} />
                      </label>
                      <button
                        type="button"
                        className="btn"
                        onClick={async () => {
                          try {
                            await navigator.clipboard.writeText(driveRedirect);
                            notify('Redirect URI copied.');
                          } catch {
                            fail('Select the redirect URI and copy it manually.');
                          }
                        }}
                      >
                        Copy Redirect URI
                      </button>
                    </div>
                    <div className="backup-fields">
                      {field('client_id', 'Client ID')}
                      {field('client_secret', 'Client Secret', true)}
                    </div>
                    <div className="backup-actions">
                      <button
                        type="button"
                        className="btn"
                        disabled={!driveReady}
                        onClick={() => void signIn()}
                      >
                        Open Google Sign-In
                      </button>
                    </div>
                    <p>
                      After consent, the loopback page may fail to load. Paste its full address or the code
                      below.
                    </p>
                    <div className="backup-fields">
                      {field('auth_code', 'Authorization Code or Redirect URL', true)}
                      {field('folder_name', 'Folder Name', false, folder)}
                    </div>
                  </>
                )}
                {mode === 's3' && (
                  <div className="backup-fields">
                    {field('endpoint', 'HTTPS Endpoint', false, 'https://…')}
                    {field('bucket', 'Bucket')}
                    {field('region', 'Region')}
                    {field('folder_prefix', 'Folder Prefix', false, folder)}
                    {field('access_key_id', 'Access Key ID', true)}
                    {field('secret_access_key', 'Secret Access Key', true)}
                  </div>
                )}
                {mode === 'custom_rclone' && (
                  <div className="backup-fields">
                    <label className="cloud-config">
                      Complete rclone.conf
                      <textarea
                        rows={6}
                        autoComplete="off"
                        spellcheck={false}
                        value={values.rclone_conf || ''}
                        onInput={(e) => edit({ ...values, rclone_conf: e.currentTarget.value })}
                      />
                    </label>
                    {field(
                      'rclone_remote',
                      'Remote and path',
                      false,
                      vault ? 'drive:dimora-cassetto' : 'primary-crypt:',
                    )}
                  </div>
                )}
                <div className="backup-fields">
                  {!vault && field('restic_password', 'Repository Passphrase', true, 'Generated if blank')}
                  <button
                    type="button"
                    className="btn primary"
                    disabled={!validReason || !complete}
                    onClick={() => void submit(false)}
                  >
                    {busy ? 'Working…' : vault ? 'Connect Cassetto' : 'Connect & Initialize Repository'}
                  </button>
                </div>
              </fieldset>
            </>
          )
        )}
      </div>
    </section>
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
          <Remote key={m.name + m.rclone_remote} remote={m} {...props} />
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
    s
      ? new Date(s).toLocaleString(undefined, { timeZone: zone, dateStyle: 'medium', timeStyle: 'short' })
      : '—';
  const last = data.runs[0];
  const hint = !data.credentials
    ? 'Cloud storage status unavailable. Check Remotes & Policy.'
    : !data.credentials.configured
      ? 'Configure cloud storage in Remotes & Policy to run backups or verify the repository.'
      : undefined;
  const remote = data.remotes.find((m) => m.name === data.settings.active_remote)!;
  const snapshots = data.snapshots.filter((s) => !filter || s.target_id === filter);
  const total = data.snapshots.reduce((sum, s) => sum + s.raw_bytes, 0);
  const ratio = data.footprint_bytes
    ? (total / data.footprint_bytes).toFixed(2) + '× logical / stored'
    : 'No measurements';
  async function restore(id: string) {
    if (!/^[a-f0-9]{64}$/.test(id) || !/^[A-Za-z0-9_:/-]+$/.test(remote.rclone_remote)) return;
    const command =
      "restic -r 'rclone:" +
      remote.rclone_remote +
      "' restore " +
      id +
      ' --target ./restore-' +
      id.slice(0, 8);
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
      {hint && <p className="backup-notice">{hint}</p>}
      <div className="backup-actions">
        {[
          ['full', 'Run Full Backup'],
          ['critical_only', 'Run Critical Only'],
          ['verify_only', 'Verify Repository'],
        ].map(([mode, title]) => (
          <button
            type="button"
            className={'btn ' + (mode === 'full' ? 'primary' : '')}
            disabled={locked || !data.credentials?.configured}
            title={hint}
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
          <select
            aria-label="Filter snapshots"
            value={filter}
            onChange={(e) => setFilter(e.currentTarget.value)}
          >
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
                      <button
                        type="button"
                        className="btn btn-sm"
                        onClick={() => void restore(s.snapshot_id)}
                      >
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
      ) : tab === 3 ? (
        <Cassetto {...actions} locked={data.read_only || !!backupError.value} />
      ) : (
        <>
          <ConnectRemote {...actions} />
          <Policy key={data.settings.updated_at} {...actions} />
        </>
      )}
    </div>
  );
}

const vaultActions = [
  ['test_remote', 'Test Remote', ''],
  ['sync_now', 'Sync Now (Override Window)', 'Start sync outside the night window? This may use LTE data.'],
  [
    'evict_cache',
    'Run Hot-Cache Eviction',
    'Remove local copies of verified originals above the cache cap? Opening them again requires cloud access.',
  ],
  [
    'disconnect',
    'Disconnect Cloud',
    'Disconnect Cassetto? Cloud-only originals will be unavailable until you resume the saved connection.',
  ],
] as const;

function Cassetto(props: Actions) {
  const [status, setStatus] = useState<CassettoStatus>();
  const [draft, setDraft] = useState<CassettoPolicy>();
  const [busy, setBusy] = useState(false);
  const [notice, notify] = useState('');
  const [connecting, setConnecting] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null);
  const request = useRef(0);
  async function refresh() {
    const id = ++request.current;
    try {
      const result = await api.cassetto();
      if (request.current === id) setStatus(result);
    } catch {
      if (request.current === id) setStatus(undefined);
    }
  }
  useEffect(() => {
    void refresh();
    const timer = window.setInterval(refresh, 15000);
    return () => window.clearInterval(timer);
  }, []);
  useEffect(() => {
    if (connecting) dialog.current?.showModal();
  }, [connecting]);

  const live = status?.reachable ? status : undefined;
  const connected = live?.cloud_connected === true;
  const disabled = props.locked || busy || !live;
  const policy = draft ?? live?.policy;
  const timestamp =
    live?.last_sync_status === 'running' ? live.last_sync_started_at : live?.last_sync_finished_at;
  async function change(path: 'policy' | 'actions' | 'connect', body: Record<string, unknown>, confirm = '') {
    if (disabled || (confirm && !window.confirm(confirm))) return;
    setBusy(true);
    notify('');
    try {
      const result = await api.changeCassetto(path, body);
      notify(
        result.queued
          ? 'Operation queued.'
          : body.action === 'test_remote'
            ? 'Remote test passed.'
            : 'Changes saved.',
      );
      if (path === 'policy') setDraft(undefined);
    } catch (error) {
      notify(String(error));
    } finally {
      await refresh();
      setBusy(false);
    }
  }
  return (
    <section className="panel">
      <header className="panel-header">
        <h2 className="panel-title">Cassetto (Family Phone Vault)</h2>
        <span className={'status-chip ' + (connected ? 'ok' : 'neutral')}>
          {!live ? 'Dimora unavailable' : connected ? 'Cloud Connected' : 'Cloud disconnected'}
        </span>
      </header>
      <div className="cloud-body">
        {live && (
          <div className="stats">
            {[
              [
                'Night Window',
                live.policy.window_start + ' – ' + live.policy.window_end,
                live.policy.timezone + (live.policy.sync_enabled ? '' : ' · disabled'),
              ],
              ['Staged Queue', live.queued + ' items', (live.staged_bytes / 2 ** 20).toFixed(1) + ' MiB'],
              [
                'Local Hot-Cache',
                (live.hot_bytes / 2 ** 30).toFixed(1) + ' / ' + live.policy.hot_cache_cap_gb + ' GiB',
                'Verified originals eligible for eviction',
              ],
              [
                'PVC Usage',
                live.pvc_used_pct == null ? '—' : live.pvc_used_pct.toFixed(1) + '%',
                'Uploads stop at 85%',
              ],
              ['Last Sync', live.last_sync_status, timestamp ? new Date(timestamp).toLocaleString() : '—'],
            ].map(([label, value, note]) => (
              <article className="stat-card" key={label}>
                <div className="stat-label">{label}</div>
                <div className="stat-value">{value}</div>
                <div className="stat-note">{note}</div>
              </article>
            ))}
          </div>
        )}
        {live?.last_sync_error && <p className="backup-error">{live.last_sync_error}</p>}
        {!live && <p>Waiting for Dimora. Status refreshes every 15 seconds.</p>}
        <div className="backup-actions">
          {!connected && (
            <>
              <button className="btn primary" disabled={disabled} onClick={() => setConnecting(true)}>
                Connect Cloud Storage
              </button>
              <button
                className="btn"
                disabled={disabled}
                onClick={() =>
                  change(
                    'connect',
                    { mode: 'resume' },
                    'Resume the previously saved remote and its sync policy?',
                  )
                }
              >
                Resume Saved Connection
              </button>
            </>
          )}
          {vaultActions.map(([action, label, prompt]) => (
            <button
              key={action}
              className="btn"
              disabled={disabled || !connected}
              onClick={() => change('actions', { action }, prompt)}
            >
              {label}
            </button>
          ))}
        </div>
        <p role="status" className="backup-notice">
          {notice}
        </p>
        {policy && (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void change(
                'policy',
                { ...policy },
                'Save this policy? Dimora will interrupt any active scheduled transfer.',
              );
            }}
          >
            <fieldset disabled={disabled}>
              <legend>Sync and storage policy</legend>
              <div className="backup-fields">
                <label className="toggle-row">
                  <input
                    type="checkbox"
                    checked={policy.sync_enabled}
                    onChange={(e) => setDraft({ ...policy, sync_enabled: e.currentTarget.checked })}
                  />
                  Sync Enabled
                </label>
                {(
                  [
                    ['window_start', 'Window start', 'time'],
                    ['window_end', 'Window end', 'time'],
                    ['timezone', 'Timezone', 'text'],
                    ['bwlimit_kbps', 'Bandwidth limit (KiB/s)', 'number'],
                    ['hot_cache_cap_gb', 'Hot-cache cap (GiB)', 'number'],
                  ] as const
                ).map(([key, label, type]) => (
                  <label key={key}>
                    {label}
                    <input
                      required
                      type={type}
                      value={policy[key]}
                      min={key === 'bwlimit_kbps' ? 1 : key === 'hot_cache_cap_gb' ? 0 : undefined}
                      max={key === 'bwlimit_kbps' ? 1000000 : key === 'hot_cache_cap_gb' ? 40 : undefined}
                      onInput={(e) =>
                        setDraft({
                          ...policy,
                          [key]: type === 'number' ? e.currentTarget.valueAsNumber : e.currentTarget.value,
                        })
                      }
                    />
                  </label>
                ))}
                <button className="btn primary" disabled={!draft}>
                  Save Policy
                </button>
              </div>
            </fieldset>
          </form>
        )}
      </div>
      {connecting && (
        <dialog
          className="cassetto-dialog"
          aria-label="Connect Cassetto cloud storage"
          ref={dialog}
          onCancel={(e) => e.preventDefault()}
        >
          <ConnectRemote
            {...props}
            locked={disabled || connected}
            vault={{ close: () => setConnecting(false), refresh }}
          />
        </dialog>
      )}
    </section>
  );
}
