import { useEffect, useRef, useState } from 'preact/hooks';
import { api } from './api';
import { catalog } from './store';
import { ConnectRemote, RecoveryDownload, useRecoveryGuard, errorMessage } from './Backups';
import type { CassettoPolicy, CassettoStatus } from './types';

const providers: Record<string, string> = {
  google_drive: 'Google Drive',
  s3: 'S3',
  b2: 'Backblaze B2',
  onedrive: 'OneDrive',
  dropbox: 'Dropbox',
};

const vaultActions = [
  ['test_remote', 'Test Remote', ''],
  ['sync_now', 'Sync Now', 'Start sync outside the night window? This may use LTE data.'],
  [
    'evict_cache',
    'Evict Hot-Cache',
    'Remove local copies of verified originals above the cache cap? Opening them again requires cloud access.',
  ],
  [
    'disconnect',
    'Disconnect',
    'Disconnect Cassetto? Cloud-only originals will be unavailable until you resume the saved connection.',
  ],
] as const;

function CloudIntegrity({ status }: { status: CassettoStatus }) {
  const { last_verify_summary: result, last_verify_at: at, last_verify_status: state } = status;
  const verified = state === 'ok' && (!result || (
    result.missing_items === 0 && result.corrupt_items === 0 &&
    (result.matched_items == null || result.matched_items === result.checked_items)
  ));
  const pending = !at && !result && !verified;
  return (
    <div className="cloud-integrity" role="status">
      <div className="backup-actions">
        <strong>Cloud Integrity</strong>
        <span className={'status-chip ' + (pending ? 'neutral' : verified ? 'ok' : 'warn')}>
          {pending ? 'Not yet verified' : verified ? 'Verified' : 'Issues Found'}
        </span>
        {at && <time dateTime={at}>Last checked {new Date(at).toLocaleString()}</time>}
      </div>
      {result && <div>
        {verified || result.matched_items != null
          ? (result.matched_items ?? result.checked_items) + '/' + result.checked_items + ' items verified'
          : result.checked_items + ' items checked'}
        {' · '}{result.missing_items} missing · {result.corrupt_items} corrupt
      </div>}
    </div>
  );
}

export function Cassetto() {
  const [status, setStatus] = useState<CassettoStatus>();
  const [draft, setDraft] = useState<CassettoPolicy>();
  const [busy, setBusy] = useState(false);
  const [notice, notify] = useState('');
  const [connecting, setConnecting] = useState(false);
  const [error, fail] = useState('');
  const [folder, setFolder] = useState('dimora-cassetto');
  const [bundle, setBundle] = useState('');
  useRecoveryGuard(busy, bundle);
  const dialog = useRef<HTMLDialogElement>(null);
  const request = useRef(0);
  async function refresh() {
    const id = ++request.current;
    try {
      const result = await api.cassetto();
      if (request.current !== id) return;
      setStatus(result);
      if (result.reachable) {
        fail('');
        notify('');
      }
    } catch (e) {
      if (request.current === id) {
        setStatus(undefined);
        fail(errorMessage(e));
      }
    }
  }
  useEffect(() => {
    void refresh();
    const timer = window.setInterval(refresh, 15000);
    window.addEventListener('refresh-cassetto', refresh);
    return () => {
      window.clearInterval(timer);
      window.removeEventListener('refresh-cassetto', refresh);
    };
  }, []);
  useEffect(() => {
    if (connecting) dialog.current?.showModal();
  }, [connecting]);

  const live = status?.reachable ? status : undefined;
  const connected = live?.cloud_connected === true;
  const disabled = !catalog.value?.mutations || catalog.value.readOnly || busy || !live || live.verify_running;
  const policy = draft ?? live?.policy;
  const timestamp =
    live?.last_sync_status === 'running' ? live.last_sync_started_at : live?.last_sync_finished_at;

  async function change(path: 'policy' | 'actions' | 'connect' | 'verify', body: Record<string, unknown>, confirm = '') {
    if (disabled || (confirm && !window.confirm(confirm))) return;
    setBusy(true);
    notify('');
    fail('');
    try {
      if (body.mode === 'inherit_backup') {
        const result = await api.connectCassetto(body);
        setBundle(result.recovery_bundle);
        await refresh();
      } else {
        const result = await api.changeCassetto(path, body);
        if (path === 'policy') setDraft(undefined);
        await refresh();
        notify(
          result.queued
            ? 'Operation queued.'
            : body.action === 'test_remote'
              ? 'Remote test passed.'
              : 'Changes saved.',
        );
      }
    } catch (e) {
      fail(errorMessage(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="cassetto">
      {live && (
        <div className="stats">
          {[
            [
              'Cloud Status',
              connected ? 'Connected' : 'Disconnected',
              'Last sync · ' +
                live.last_sync_status +
                (timestamp ? ' · ' + new Date(timestamp).toLocaleString() : ''),
            ],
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
          ].map(([label, value, note]) => (
            <article className="stat-card" key={label}>
              <div className="stat-label">{label}</div>
              <div className="stat-value">{value}</div>
              <div className="stat-note">{note}</div>
            </article>
          ))}
        </div>
      )}
      <section className="panel">
        <header className="panel-header">
          <h2 className="panel-title">Cloud Storage</h2>
          <a className="jobs-link" href="#/jobs/cassetto">View in Jobs →</a>
        </header>
        <div className="panel-body cloud-body">
          {live && !bundle && (
            <div className="backup-actions integrity-row">
              <CloudIntegrity status={live} />
              <button
                className="btn"
                disabled={disabled || !connected}
                onClick={() => change('verify', {}, 'Verify the entire cloud vault? This can take several minutes and use LTE data.')}
              >
                {live.verify_running ? 'Verifying…' : 'Verify Cloud Integrity'}
              </button>
            </div>
          )}
          {bundle ? (
            <RecoveryDownload bundle={bundle} filename="cassetto-recovery.txt" close={() => setBundle('')} />
          ) : !live ? (
            <span role="status">
              {status ? 'Dimora unavailable. Retrying every 15 seconds.' : 'Checking cloud storage…'}
            </span>
          ) : connected ? (
            <div className="backup-actions">
              {vaultActions.map(([action, label, prompt]) => (
                <button
                  key={action}
                  className="btn"
                  disabled={disabled}
                  onClick={() => change('actions', { action }, prompt)}
                >
                  {label}
                </button>
              ))}
            </div>
          ) : (
            <>
              {live.backup_remote_available && (
                <p className="cloud-hint">
                  Use a new folder in the backup account. Cassetto creates its own encryption keys and offers
                  a one-time recovery download.
                </p>
              )}
              <div className="backup-actions cloud-setup">
                {live.backup_remote_available && (
                  <>
                    <label>
                      Folder name
                      <input
                        disabled={disabled}
                        value={folder}
                        maxLength={255}
                        onInput={(e) => setFolder(e.currentTarget.value)}
                      />
                    </label>
                    <button
                      className="btn primary"
                      disabled={disabled || !folder.trim()}
                      onClick={() =>
                        change(
                          'connect',
                          { mode: 'inherit_backup', folder_name: folder },
                          live.has_saved_remote
                            ? 'Replace the saved connection with new keys? Existing files require the original recovery bundle.'
                            : '',
                        )
                      }
                    >
                      Use Shared Backup Remote (
                      {providers[live.backup_remote_type] ?? live.backup_remote_type})
                    </button>
                  </>
                )}
                {live.has_saved_remote && (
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
                )}
                <button className="btn" disabled={disabled} onClick={() => setConnecting(true)}>
                  Use Separate Account
                </button>
              </div>
            </>
          )}
          {(error || (connected && live?.last_sync_error)) && (
            <p className="backup-error" role="alert">
              {error || live?.last_sync_error}
            </p>
          )}
          {notice && !error && (
            <p className="backup-notice" role="status">
              {notice}
            </p>
          )}
        </div>
      </section>
      {policy && (
        <form
          className="panel"
          onSubmit={(e) => {
            e.preventDefault();
            void change(
              'policy',
              { ...policy },
              'Save this policy? Dimora will interrupt any active scheduled transfer.',
            );
          }}
        >
          <header className="panel-header">
            <h2 className="panel-title">Sync &amp; Storage Policy</h2>
            <button type="submit" className="btn primary" disabled={disabled || !draft}>
              Save Policy
            </button>
          </header>
          <div className="panel-body">
            <fieldset disabled={disabled} className="backup-fields">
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
            </fieldset>
          </div>
        </form>
      )}
      {connecting && (
        <dialog
          className="cassetto-dialog"
          aria-label="Use a separate cloud account"
          ref={dialog}
          onCancel={(e) => e.preventDefault()}
        >
          <ConnectRemote
            locked={disabled || connected}
            vault={{ close: () => setConnecting(false), refresh }}
          />
        </dialog>
      )}
    </div>
  );
}
