import { useState } from 'preact/hooks';
import { locked, paths, request, useResource } from '../api';
import type { Account, Remote, State, Vault, Webhooks } from '../types';
import {
  Action,
  Button,
  Card,
  Commit,
  ConfirmModal,
  Field,
  Filters,
  Load,
  SlideDrawer,
  Status,
  Toggle,
} from '../design/Primitives';

function Messaging() {
  const health = useResource<{ healthy: boolean }>('/api/v2/connectors/signal/health', 30000),
    accounts = useResource<{ items: Account[]; readOnly: boolean }>(paths.account);
  const hooks = useResource<Webhooks>('/api/v2/connectors/webhooks', 30000);
  const [qr, show] = useState(false),
    [error, fail] = useState(false);
  return (
    <div class="split">
      <Card title="Signal Transport">
        <p>signal-api</p>
        <Load from={health}>
          {(h) => (
            <div>
              <Status value={h.healthy ? 'Healthy' : 'Offline'} />
            </div>
          )}
        </Load>
        <Load from={accounts}>
          {(a) => (
            <>
              {!a.items?.length && <p>No linked accounts</p>}
              {a.items?.map((x) => (
                <div class="row spread line">
                  <code>{x.masked}</code>
                  {x.active ? (
                    <Status value="Active" />
                  ) : (
                    <Action
                      label="Activate"
                      disabled={a.readOnly}
                      change={{
                        path: paths.account + '/activate',
                        method: 'PUT',
                        body: { accountId: x.id },
                      }}
                    >
                      Switch Signal identity to {x.masked}?
                    </Action>
                  )}
                </div>
              ))}
            </>
          )}
        </Load>
        <Button
          disabled={locked()}
          onClick={() => {
            fail(false);
            show(true);
          }}
        >
          Link with QR code
        </Button>
        {qr && (
          <SlideDrawer title="Link Signal device" modal close={() => show(false)}>
            <p>Scan this code from Linked Devices in Signal, then refresh the account list.</p>
            {error ? (
              <div role="alert">Unable to load the QR code.</div>
            ) : (
              <img
                src={paths.account + '/link'}
                alt="Signal linking QR code"
                onError={() => fail(true)}
              />
            )}
          </SlideDrawer>
        )}
      </Card>
      <Card title="Trello Webhook Receiver">
        <p>integrations-receiver</p>
        <Load from={hooks}>
          {(h) => (
            <>
              <div>
                <Status value={h.healthy ? 'Healthy' : 'Offline'} />
              </div>
              <div class="line">Callback · {h.callback_configured ? 'Configured' : 'Missing'}</div>
              <div>
                Recent stream events ·{' '}
                {h.stream_available ? h.recent_event_ids?.length || 0 : 'Stream unavailable'}
              </div>
            </>
          )}
        </Load>
      </Card>
    </div>
  );
}
function Provider({ id, title }: { id: string; title: string }) {
  const [rotate, show] = useState(false),
    [value, set] = useState(''),
    [iteration, check] = useState(0);
  const metadata = useResource<State<never>>(paths.ai + id + '/key');
  return (
    <Card title={title}>
      <Load from={metadata}>
        {(m) => (
          <>
            <p>{m.set ? '•••• ' + (m.last4 || '') : 'Key unavailable'} · masked reads only</p>
            {m.note && <p>{m.note}</p>}
            <code>{m.checksum || '—'}</code>
          </>
        )}
      </Load>
      <Probe id={id} key={iteration} />
      <div class="row">
        <Button onClick={() => check(iteration + 1)}>Check reachability</Button>
        <Button disabled={locked()} onClick={() => show(true)}>
          Rotate key
        </Button>
      </div>
      {rotate && (
        <ConfirmModal
          title={'Rotate ' + title + ' key'}
          disabled={!value.trim()}
          close={() => {
            set('');
            show(false);
          }}
          change={{ path: paths.ai + id + '/key', method: 'PUT', body: { value } }}
        >
          <Field label="New key · write-only" value={value} set={set} type="password" />
        </ConfirmModal>
      )}
    </Card>
  );
}
function Probe({ id }: { id: string }) {
  const status = useResource<
    | { state: string; message: string; activationMessage: string }
    | { configured: boolean; healthy: boolean }
  >(paths.ai + id);
  return (
    <Load from={status}>
      {(s) => (
        <div>
          {'state' in s ? (
            <>
              <Status value={s.state} />
              <p>
                {s.message} {s.activationMessage}
              </p>
            </>
          ) : (
            <Status value={!s.configured ? 'Not configured' : s.healthy ? 'Healthy' : 'Unreachable'} />
          )}
        </div>
      )}
    </Load>
  );
}
function authorizationCode(raw = '') {
  try {
    const v = raw.trim();
    return v.startsWith('http://') ? new URL(v).searchParams.get('code') || '' : decodeURIComponent(v);
  } catch {
    return '';
  }
}
const modes: Record<string, string> = {
  'Google Drive': 'google_drive',
  'S3 / R2': 's3',
  'Custom rclone.conf': 'custom_rclone',
};
function Wizard({
  remote,
  close,
  busy,
  wait,
}: {
  remote: Remote;
  close: () => void;
  busy: boolean;
  wait: (b: boolean) => void;
}) {
  const [mode, choose] = useState('Google Drive'),
    [values, edit] = useState<Record<string, string>>({}),
    [init, initialize] = useState(false),
    [url, link] = useState(''),
    [error, fail] = useState(''),
    [oauth, loading] = useState(false);
  const field = (key: string, label: string, type = 'text') => (
    <Field
      label={label}
      type={type}
      disabled={busy || oauth || locked()}
      value={values[key]}
      set={(v) => {
        edit({ ...values, [key]: v });
        if (key.startsWith('client_')) link('');
      }}
    />
  );
  async function auth() {
    loading(true);
    fail('');
    link('');
    try {
      const response = await request<{ url: string }>(
        paths.oauth + '?client_id=' + encodeURIComponent(values.client_id),
        { headers: { 'X-OAuth-Client-Secret': values.client_secret } },
      );
      link(response.url);
    } catch (e) {
      fail(String(e));
    } finally {
      loading(false);
    }
  }
  return (
    <SlideDrawer title="Connect Cloud Remote" busy={busy || oauth} close={close}>
      <Filters
        values={Object.keys(modes)}
        selected={mode}
        onSelect={(v) => {
          if (!busy && !oauth) {
            choose(v);
            edit({});
            link('');
            fail('');
          }
        }}
      />
      {mode === 'Google Drive' ? (
        <>
          {field('client_id', 'Google Desktop Client ID')}
          {field('client_secret', 'Client secret', 'password')}
          <Button disabled={!values.client_id || !values.client_secret || oauth} onClick={auth}>
            Prepare PKCE sign-in
          </Button>
          {error && <div role="alert">{error}</div>}
          {url && (
            <>
              <a target="_blank" rel="noopener noreferrer" href={url}>
                Authorize with Google ↗
              </a>
              <small>Copy the code from the redirected localhost URL within 10 minutes.</small>
              {field('auth_code', 'Authorization code or redirected URL', 'password')}
            </>
          )}
          {field('folder_name', 'Folder (optional)')}
        </>
      ) : mode === 'S3 / R2' ? (
        <>
          {field('endpoint', 'HTTPS endpoint')}
          {field('bucket', 'Bucket')}
          {field('region', 'Region')}
          {field('access_key_id', 'Access key ID', 'password')}
          {field('secret_access_key', 'Secret access key', 'password')}
          {field('folder_prefix', 'Folder prefix (optional)')}
        </>
      ) : (
        <>
          {field('rclone_conf', 'rclone.conf', 'longtext')}
          {field('rclone_remote', 'Remote path (default primary-crypt:)')}
        </>
      )}
      {field('restic_password', 'Restic password (blank generates a new password)', 'password')}
      <Toggle label="Initialize and test repository" value={init} set={initialize} />
      {remote.exists && (
        <div role="alert">
          Replacing credentials can prevent access to existing snapshots. Keep the previous recovery
          bundle and reuse the password for an existing repository.
        </div>
      )}
      <Commit
        label={remote.exists ? 'Replace credentials' : 'Connect Cloud Storage'}
        disabled={
          mode === 'Google Drive'
            ? !url || !authorizationCode(values.auth_code)
            : mode === 'S3 / R2'
              ? ['endpoint', 'bucket', 'region', 'access_key_id', 'secret_access_key'].some(
                  (k) => !values[k],
                )
              : !values.rclone_conf
        }
        change={{
          path: paths.connect,
          body: {
            ...values,
            auth_code: mode === 'Google Drive' ? authorizationCode(values.auth_code) : undefined,
            mode: modes[mode],
            init_repo: init,
            replace_checksum: remote.checksum,
          },
        }}
        done={close}
        onBusy={wait}
      />
    </SlideDrawer>
  );
}
function Storage() {
  const remote = useResource<Remote>(paths.credentials),
    vault = useResource<Vault>(paths.vault + '/status');
  const [wizard, show] = useState<Remote>(),
    [busy, wait] = useState(false);
  return (
    <Card title="Shared Rclone / Restic remote">
      <Load from={remote}>
        {(r) => (
          <>
            <div class="row">
              <code>primary-crypt:</code>
              <Status
                value={r.has_rclone_conf && r.has_restic_password ? 'Configured' : 'Not configured'}
              />
              {r.remote_type}
            </div>
            <code>{r.checksum}</code>
            <div class="row">
              <Action
                label="Test Remote"
                disabled={!r.has_rclone_conf || !r.has_restic_password}
                change={{ path: '/api/backups/credentials/test' }}
              >
                Queue a repository probe. This may initialize the repository.
              </Action>
              <Button class="primary" disabled={locked()} onClick={() => show(r)}>
                Connect Cloud Remote
              </Button>
            </div>
          </>
        )}
      </Load>
      <Load from={vault}>
        {(v) => (
          <div class="line row spread">
            Cassetto
            {v.cloud_connected ? (
              <Status value="Connected" />
            ) : v.has_saved_remote ? (
              <a href="#/cassetto/status">Reconnect saved vault →</a>
            ) : v.backup_remote_available ? (
              <Action
                label="Use shared remote"
                change={{ path: paths.vault + '/connect', body: { mode: 'inherit_backup' } }}
              >
                Create dimora-cassetto with new encryption keys on this remote.
              </Action>
            ) : (
              <p>Shared connection unavailable</p>
            )}
          </div>
        )}
      </Load>
      {wizard && <Wizard remote={wizard} close={() => show(undefined)} busy={busy} wait={wait} />}
    </Card>
  );
}
export function Connectors({ tab }: { tab: string }) {
  return tab === 'messaging' ? (
    <Messaging />
  ) : tab === 'storage' ? (
    <Storage />
  ) : (
    <div class="split">
      <Provider id="openrouter" title="OpenRouter" />
      <Provider id="nvidia" title="NVIDIA NIM" />
    </div>
  );
}
