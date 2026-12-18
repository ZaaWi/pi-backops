import { useState } from 'preact/hooks';
import { type Change, locked, useResource, paths } from '../api';
import {
  Action,
  Button,
  Card,
  Commit,
  Field,
  Load,
  Pill,
  SlideDrawer,
  DataTable,
} from '../design/Primitives';
export const gateway = '/api/v2/runtimes/ai-gateway';
export type Alias = {
  alias: string;
  runtime: string;
  provider: string;
  key_profile?: string;
  upstream_model: string;
  data_class: string;
  timeout_sec: number;
  daily_budget_usd: number;
  fallback_alias: string | null;
  enabled: boolean;
};
export type Models = { models: Alias[]; aliases: string[]; native_free: string[] };
export type Item = { id: string; context_length: number; free: boolean };
type Provider = {
  id: string;
  configured: boolean;
  fingerprint: string;
  last_verified: string | null;
  health: string;
  version?: string;
};
type Stats = {
  usage: number;
  limit: number | null;
  limit_remaining: number | null;
  credits: number | null;
  credit_error?: string;
  requests: number;
  errors: number;
  tokens_in: number;
  tokens_out: number;
};
const titles: Record<string, string> = {
  openrouter: 'OpenRouter',
  nvidia: 'NVIDIA NIM',
  opencode: 'OpenCode Runtime',
  ollama: 'Ollama',
};
function LiveStats({ profile }: { profile?: string }) {
  const stats = useResource<Stats>(
    paths.ai + 'openrouter/stats' + (profile ? '?profile=' + encodeURIComponent(profile) : ''),
    60000,
  );
  return (
    <Load from={stats}>
      {(s) => (
        <div>
          <p>
            Account credits {s.credits == null ? 'unavailable' : '$' + s.credits} · Usage ${s.usage}{' '}
            · Limit {s.limit == null ? 'unlimited' : '$' + s.limit}{' '}
            {s.limit_remaining != null && ' · $' + s.limit_remaining + ' left'}
          </p>
          {s.credit_error && <small>Credits unavailable · {s.credit_error}</small>}
          {!profile && (
            <p>
              Local runs · {s.requests} requests · {s.errors} errors · {s.tokens_in} in /{' '}
              {s.tokens_out} out
            </p>
          )}
        </div>
      )}
    </Load>
  );
}
type Review = (title: string, change: Change) => void;
function Whitelist({ item, models, review }: { item: Item; models: Alias[]; review: Review }) {
  if (!item.free) return <>Paid</>;
  const aliases = models.filter((m) => m.runtime === 'opencode' && m.upstream_model === item.id);
  if (!aliases.length)
    return (
      <Button
        disabled={locked()}
        onClick={() =>
          review('Enable ' + item.id, {
            path: gateway + '/models',
            body: {
              alias: 'opencode/' + item.id,
              provider: 'opencode',
              runtime: 'opencode',
              upstream_model: item.id,
              data_class: 'B',
              timeout_sec: 180,
              enabled: true,
              fallback_alias: null,
            },
          })
        }
      >
        Enable
      </Button>
    );
  return (
    <>
      {aliases.map((m) => {
        const label = m.enabled ? 'Disable' : 'Enable';
        return (
          <Button
            disabled={locked()}
            onClick={() =>
              review(label + ' ' + m.alias, {
                path: gateway + '/models/' + m.alias,
                method: 'PUT',
                body: { ...m, enabled: !m.enabled },
              })
            }
          >
            {label}
            {aliases.length > 1 ? ' ' + m.alias : ''}
          </Button>
        );
      })}
    </>
  );
}
export type Profile = {
  label: string;
  is_default: boolean;
  masked_fingerprint: string;
  last_verified_at: string | null;
};
function Profiles({ id, close }: { id: string; close: () => void }) {
  const base = paths.ai + id,
    path = base + '/profiles';
  const profiles = useResource<Profile[]>(path);
  const [selected, pick] = useState(''),
    [action, choose] = useState(''),
    [label, name] = useState(''),
    [key, edit] = useState(''),
    [busy, wait] = useState(false);
  const reset = () => {
    choose('');
    edit('');
    name('');
  };
  return (
    <SlideDrawer title={titles[id] + ' keys'} close={close} busy={busy}>
      <Load from={profiles}>
        {(rows) => {
          const p = rows.find((v) => v.label === selected) || rows.find((v) => v.is_default);
          const verifying = action === 'verify',
            adding = action === 'add',
            writing = adding || action === 'rotate';
          if (action)
            return (
              <>
                <h3>
                  {verifying
                    ? 'Verify · ' + p?.label
                    : adding
                      ? 'Add key'
                      : action === 'default'
                        ? 'Make default · ' + p?.label
                        : action === 'rotate'
                          ? 'Rotate · ' + p?.label
                          : 'Delete · ' + p?.label}
                </h3>
                {adding && (
                  <Field
                    label="Profile name"
                    value={label}
                    set={name}
                    help="Up to 40 characters. Use letters, numbers, spaces or . _ ( ) -"
                  />
                )}
                {writing && <Field type="password" label="API key" value={key} set={edit} />}
                {!verifying && (
                  <small>
                    Saving restarts LiteLLM. Aliases using the provider default follow default
                    changes.
                  </small>
                )}
                <Commit
                  label={verifying ? 'Verify' : action === 'delete' ? 'Delete key' : 'Save'}
                  danger={action === 'delete'}
                  discard={busy ? undefined : reset}
                  onBusy={wait}
                  disabled={(writing && !key.trim()) || (adding && !label.trim())}
                  change={
                    verifying
                      ? { path: base + '/check?profile=' + encodeURIComponent(p?.label || '') }
                      : {
                          method: 'PUT',
                          path,
                          body: {
                            action,
                            label: adding ? label.trim() : p?.label,
                            ...(writing ? { key: key.trim() } : {}),
                          },
                        }
                  }
                  done={() => {
                    pick(adding ? label.trim() : action === 'delete' ? '' : p?.label || '');
                    reset();
                  }}
                />
              </>
            );
          return (
            <>
              <div class="row spread">
                {p && (
                  <label>
                    Key profile
                    <select value={p.label} onChange={(e) => pick(e.currentTarget.value)}>
                      {rows.map((v) => (
                        <option value={v.label}>
                          {v.label}
                          {v.is_default ? ' · Default' : ''}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                <Button disabled={locked()} onClick={() => choose('add')}>
                  Add key
                </Button>
              </div>
              {p && (
                <>
                  <small>
                    <code>{p.masked_fingerprint}</code> ·{' '}
                    {p.last_verified_at
                      ? 'Verified ' + new Date(p.last_verified_at).toLocaleString()
                      : 'Not yet verified'}
                  </small>
                  {id === 'openrouter' && <LiveStats profile={p.label} />}
                  <div class="row">
                    <Button disabled={locked()} onClick={() => choose('verify')}>
                      Verify
                    </Button>
                    <Button disabled={locked()} onClick={() => choose('rotate')}>
                      Rotate
                    </Button>
                    {!p.is_default && (
                      <Button disabled={locked()} onClick={() => choose('default')}>
                        Make default
                      </Button>
                    )}
                    <Button disabled={locked() || p.is_default} onClick={() => choose('delete')}>
                      Delete
                    </Button>
                  </div>
                </>
              )}
            </>
          );
        }}
      </Load>
    </SlideDrawer>
  );
}
function Pins({ id, items, review }: { id: string; items: Item[]; review: Review }) {
  const path = paths.ai + id + '/pins',
    pins = useResource<string[]>(path);
  return (
    <Load from={pins}>
      {(list) => (
        <DataTable
          rows={items}
          columns={[
            ['Model', (m) => <code>{m.id}</code>],
            ['Context', (m) => m.context_length?.toLocaleString() || '—'],
            [
              'Shortlist',
              (m) => (
                <Button
                  disabled={locked()}
                  onClick={() =>
                    review((list.includes(m.id) ? 'Unpin ' : 'Pin ') + m.id, {
                      method: 'PUT',
                      path,
                      body: { model: m.id, pinned: !list.includes(m.id) },
                    })
                  }
                >
                  {list.includes(m.id) ? 'Unpin' : 'Pin'}
                </Button>
              ),
            ],
          ]}
        />
      )}
    </Load>
  );
}
function Browse({ id, close }: { id: string; close: () => void }) {
  const list = useResource<Item[]>(paths.ai + id + '/models'),
    models = useResource<Models>(gateway + '/models');
  const [filter, set] = useState('All'),
    [pending, confirm] = useState<{ title: string; change: Change }>(),
    [busy, wait] = useState(false);
  const review: Review = (title, change) => confirm({ title, change });
  const reset = () => confirm(undefined);

  return (
    <SlideDrawer title={titles[id] + ' models'} close={close} busy={busy}>
      {pending && (
        <>
          <h3>{pending.title}</h3>
          {id === 'opencode' && (
            <small>Saving updates the whitelist and restarts the runtimes.</small>
          )}
          <Commit
            change={pending.change}
            discard={busy ? undefined : reset}
            done={reset}
            onBusy={wait}
          />
        </>
      )}
      <div hidden={!!pending}>
        {id === 'opencode' && (
          <p>{models.data?.native_free.length || 0} enabled · free models only</p>
        )}
        {['openrouter', 'opencode'].includes(id) && (
          <Field
            label="Price"
            disabled={false}
            value={filter}
            set={set}
            options={['All', 'Free', 'Paid']}
          />
        )}
        <Load from={list}>
          {(items) =>
            ['openrouter', 'nvidia'].includes(id) ? (
              <Pins
                review={review}
                id={id}
                items={items.filter((m) => filter === 'All' || m.free === (filter === 'Free'))}
              />
            ) : (
              <DataTable
                rows={items.filter((m) => filter === 'All' || m.free === (filter === 'Free'))}
                columns={[
                  ['Model', (m) => <code>{m.id}</code>],
                  ['Context', (m) => m.context_length?.toLocaleString() || '—'],
                  [
                    'Access',
                    (m) =>
                      id === 'opencode' ? (
                        <Load from={models}>
                          {(v) => <Whitelist review={review} item={m} models={v.models} />}
                        </Load>
                      ) : m.free ? (
                        'Free'
                      ) : id === 'openrouter' ? (
                        'Paid'
                      ) : (
                        'Provider'
                      ),
                  ],
                ]}
              />
            )
          }
        </Load>
      </div>
    </SlideDrawer>
  );
}
function ProviderCard({ p }: { p: Provider }) {
  const [drawer, show] = useState('');
  const close = () => show('');
  const path = paths.ai + p.id,
    cloud = ['openrouter', 'nvidia'].includes(p.id);
  return (
    <Card title={titles[p.id]} action={<Pill>{p.configured ? 'Configured' : 'Missing'}</Pill>}>
      <p>
        {p.health} {p.version} <code>{p.fingerprint}</code>
      </p>
      <small>
        Last verified · {p.last_verified ? new Date(p.last_verified).toLocaleString() : 'Never'}
      </small>
      {p.id === 'openrouter' && p.configured && <LiveStats />}
      <div class="row">
        {cloud && (
          <Button disabled={locked()} onClick={() => show('key')}>
            Manage keys
          </Button>
        )}
        <Action label="Test Connection" disabled={!p.configured} change={{ path: path + '/check' }}>
          Verify {titles[p.id]} access?
        </Action>
        <Button onClick={() => show('models')}>
          {p.id === 'opencode' ? 'Browse Models & Edit Whitelist' : 'Browse Models'}
        </Button>
      </div>
      {drawer === 'key' && <Profiles id={p.id} close={close} />}
      {drawer === 'models' && <Browse id={p.id} close={close} />}
    </Card>
  );
}
export function Providers() {
  const list = useResource<Provider[]>('/api/v2/connectors/ai');
  return (
    <Load from={list}>
      {(rows) => (
        <div class="split">
          {rows.map((p) => (
            <ProviderCard key={p.id} p={p} />
          ))}
        </div>
      )}
    </Load>
  );
}
