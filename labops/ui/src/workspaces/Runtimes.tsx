import { cloudProviders, gateway, type Alias, type Models, type Item, type Profile } from './Providers';
import { DataOps } from './DataOps';
import { CatalogButton } from './ModelCatalog';
import { ReusableProfiles } from './TaskProfiles';
import { useState } from 'preact/hooks';
import { catalog, locked, paths, useResource } from '../api';
import type { Sender, State } from '../types';
import {
  Action,
  Button,
  Card,
  ConfirmModal,
  DataTable,
  Field,
  Filters,
  Load,
  MutationBar,
  Pill,
  SlideDrawer,
  TabBar,
  Toggle,
} from '../design/Primitives';

function Senders() {
  const source = useResource<{ items: Sender[]; readOnly: boolean }>(paths.senders);
  const [row, set] = useState<Sender>(),
    [number, phone] = useState('');
  return (
    <Card
      title="Authorized senders"
      action={
        <Button
          disabled={locked()}
          onClick={() => set({ id: '', masked: '', label: '', enabled: true })}
        >
          Authorize sender
        </Button>
      }
    >
      <Load from={source}>
        {(s) => (
          <DataTable
            rows={s.items}
            size={5}
            search={false}
            columns={[
              ['Sender', (x) => x.label, (x) => x.label],
              ['Phone', (x) => <code>{x.masked}</code>],
              ['Access', (x) => (x.enabled ? 'Enabled' : 'Disabled')],
              [
                'Manage',
                (x) => (
                  <div class="row">
                    <Button disabled={locked() || s.readOnly} onClick={() => set(x)}>
                      Edit
                    </Button>
                    <Action
                      danger
                      label="Remove"
                      disabled={s.readOnly}
                      change={{ method: 'DELETE', path: paths.senders + '/' + x.id }}
                    >
                      Revoke access for {x.label}?
                    </Action>
                  </div>
                ),
              ],
            ]}
          />
        )}
      </Load>
      {row && (
        <ConfirmModal
          title={row.id ? 'Edit sender' : 'Authorize sender'}
          disabled={!row.label.trim() || (!row.id && !number)}
          close={() => {
            set(undefined);
            phone('');
          }}
          change={{
            path: paths.senders + (row.id ? '/' + row.id : ''),
            method: row.id ? 'PUT' : 'POST',
            body: row.id
              ? { label: row.label, enabled: row.enabled }
              : { number, label: row.label },
          }}
        >
          <Field label="Label" value={row.label} set={(label) => set({ ...row, label })} />
          {row.id ? (
            <Toggle
              label="Enabled"
              value={row.enabled}
              set={(enabled) => set({ ...row, enabled })}
            />
          ) : (
            <Field label="Phone number (E.164)" value={number} set={phone} type="tel" />
          )}
        </ConfirmModal>
      )}
    </Card>
  );
}

type Settings = Record<string, string | boolean | number>;
const signalTabs = {
  identity: 'Identity & Senders',
  assistant: 'Assistant & Model',
  agent: 'Agent & Delivery',
};
const gatewayTabs = { models: 'Models & Routing', profiles: 'Profiles' };
function group(name: string) {
  if (
    ['mode', 'audit-content', 'self-talk', 'history-ttl-seconds', 'idle-nap-seconds'].includes(name)
  )
    return 'identity';
  return /^(agent-|signal-|max-reply-)/.test(name) ? 'agent' : 'assistant';
}
function Signal({ sub }: { sub: string }) {
  const models = useResource<Models>(gateway + '/models');
  const path = '/api/v2/runtimes/signal-bot';
  const source = useResource<State<Settings>>(path),
    [draft, edit] = useState<Settings>();
  const fields = catalog.value?.scopes.find((x) => x.name === 'signal-bot')?.fields || [];
  return (
    <>
      {sub === 'identity' && <Senders />}
      <Load from={source}>
        {(state) => {
          const doc = draft || state.doc;
          if (!doc) return <p>{state.note || 'Configuration unavailable'}</p>;
          return (
            <>
              <Card title="signal-bot-config" action={<Pill>Hot reload</Pill>}>
                <div class="fields">
                  {fields
                    .filter((f) => group(f.name) === sub)
                    .map((f) => {
                      const value = doc[f.name] ?? f.default;
                      const set = (v: string | boolean) =>
                        edit({ ...doc, [f.name]: f.type === 'number' ? Number(v) : v });
                      return f.type === 'bool' ? (
                        <div key={f.name}>
                          <Toggle label={f.label} value={value === true} set={set} />
                          <small>{f.help}</small>
                        </div>
                      ) : (
                        <Field
                          key={f.name}
                          disabled={state.readOnly || locked()}
                          label={f.label + (f.unit ? ' (' + f.unit + ')' : '')}
                          help={f.help}
                          type={f.type}
                          min={f.min}
                          max={f.max}
                          step={f.step}
                          options={
                            f.name.endsWith('gateway-model') && models.data
                              ? Array.from(new Set([String(value), ...models.data.aliases]))
                              : f.options
                          }
                          value={String(value ?? '')}
                          set={set}
                        />
                      );
                    })}
                </div>
              </Card>
              {draft && (
                <MutationBar
                  change={{ path, method: 'PUT', body: { doc } }}
                  discard={() => edit(undefined)}
                />
              )}
            </>
          );
        }}
      </Load>
    </>
  );
}
export function Runtimes({ tab, sub }: { tab: string; sub: string }) {
  if (tab === 'dataops') return <DataOps />;
  const bot = tab === 'signal-bot',
    tabs = bot ? signalTabs : gatewayTabs,
    active = Object.hasOwn(tabs, sub) ? sub : Object.keys(tabs)[0];
  return (
    <>
      <TabBar base={'runtimes/' + tab} active={active} tabs={tabs} />
      {bot ? (
        <Signal sub={active} />
      ) : active === 'profiles' ? (
        <ReusableProfiles />
      ) : (
        <Routing />
      )}
    </>
  );
}

const blank: Alias = {
  alias: '',
  runtime: 'litellm',
  provider: 'openrouter',
  upstream_model: '',
  timeout_sec: 120,
  daily_budget_usd: 0,
  data_class: 'B',
  fallback_alias: null,
  enabled: true,
};
const none = 'None — fail loudly';
function ProfileChoice({
  provider,
  value,
  set,
}: {
  provider: string;
  value: string;
  set: (v: string) => void;
}) {
  const source = useResource<Profile[]>(paths.ai + provider + '/profiles');
  return (
    <Load from={source}>
      {(rows) => (
        <label>
          Key profile
          <select disabled={locked()} value={value} onChange={(e) => set(e.currentTarget.value)}>
            <option value="">
              Provider default · {rows.find((p) => p.is_default)?.label || 'Not configured'}
            </option>
            {rows.map((p) => (
              <option value={p.label}>{p.label}</option>
            ))}
          </select>
        </label>
      )}
    </Load>
  );
}
function ModelForm({
  initial,
  models,
  close,
}: {
  initial: Alias;
  models: Alias[];
  close: () => void;
}) {
  const [m, set] = useState(initial),
    edit = !!initial.alias;
  const patch = (v: Partial<Alias>) => set({ ...m, ...v });
  const [query, search] = useState('');
  const cloud = m.runtime === 'litellm';
  const source = useResource<string[] | Item[]>(
    paths.ai + m.provider + (cloud || m.runtime === 'opencode' ? '/pins' : '/models'),
  );
  const ids = (source.data || []).map((v) => (typeof v === 'string' ? v : v.id));
  const choices = m.runtime === 'opencode' && initial.upstream_model
    ? Array.from(new Set([...ids, initial.upstream_model]))
    : ids;
  const filtered = choices.filter((v) => v.toLowerCase().includes(query.toLowerCase()));
  const alias = m.alias.trim();
  const timeout = Number(m.timeout_sec);
  const fallback = m.fallback_alias?.trim() ? m.fallback_alias : null;
  const fallbacks = models
    .filter(
      (x) =>
        x.enabled &&
        !x.fallback_alias &&
        x.alias !== alias &&
        x.data_class <= m.data_class &&
        (m.runtime === 'opencode' || x.runtime !== 'opencode'),
    )
    .map((x) => x.alias);
  return (
    <ConfirmModal
      title={edit ? 'Edit Alias' : 'Create Alias'}
      close={close}
      disabled={
        !alias ||
        !m.upstream_model ||
        !Number.isInteger(timeout) ||
        timeout < 1 ||
        timeout > 900 ||
        m.daily_budget_usd < 0 ||
        (!!fallback && !fallbacks.includes(fallback))
      }
      change={{
        path: gateway + '/models' + (edit ? '/' + initial.alias : ''),
        method: edit ? 'PUT' : 'POST',
        body: { ...m, alias, timeout_sec: timeout, fallback_alias: fallback },
      }}
    >
      <Field
        label="Alias"
        value={m.alias}
        disabled={edit || locked()}
        set={(alias) => patch({ alias })}
      />
      <Field
        label="Runtime"
        options={['litellm', 'ollama', 'opencode']}
        value={m.runtime}
        set={(runtime) =>
          patch({
            runtime,
            key_profile: '',
            provider: runtime === 'litellm' ? 'openrouter' : runtime,
            upstream_model: '',
            data_class: runtime === 'ollama' ? 'A' : 'B',
            fallback_alias: null,
          })
        }
      />
      <Field
        label="Provider"
        options={cloud ? cloudProviders : [m.runtime]}
        value={m.provider}
        set={(provider) => patch({ provider, key_profile: '', upstream_model: '' })}
      />
      {cloud && (
        <ProfileChoice
          provider={m.provider}
          value={m.key_profile || ''}
          set={(key_profile) => patch({ key_profile })}
        />
      )}
      {(choices.length > 8 || query) && (
        <Field type="search" label="Filter shortlist" value={query} set={search} />
      )}
      <Field
        label="Upstream Model"
        options={Array.from(
          new Set([
            '',
            m.upstream_model,
            ...(m.provider === initial.provider ? [initial.upstream_model] : []),
            ...filtered.slice(0, 30),
          ]),
        )}
        value={m.upstream_model}
        set={(upstream_model) => patch({ upstream_model })}
        help={
          filtered.length > 30
            ? 'Showing 30 matches. Refine your filter.'
            : m.runtime === 'ollama'
              ? undefined
              : 'Manage the shortlist under Connectors → Providers → Browse Models.'
        }
      />
      {source.error && m.runtime !== 'opencode' && (
        <small role="alert">Shortlist unavailable</small>
      )}
      <Field
        label="Data Class"
        options={m.runtime === 'ollama' ? ['A', 'B', 'C'] : ['B', 'C']}
        value={m.data_class}
        set={(data_class) => patch({ data_class, fallback_alias: null })}
      />
      <Field
        label="Timeout (s)"
        type="number"
        min={1}
        max={900}
        value={m.timeout_sec}
        set={(v) => patch({ timeout_sec: Number(v) })}
      />
      <Field
        label="Daily Budget (USD)"
        help="Zero leaves the gateway budget uncapped."
        type="number"
        min={0}
        step="any"
        value={m.daily_budget_usd}
        set={(v) => patch({ daily_budget_usd: +v })}
      />
      <Field
        label="Explicit Fallback"
        options={[none, ...fallbacks]}
        value={fallback || none}
        set={(v) => patch({ fallback_alias: v === none ? null : v })}
      />
      <Toggle label="Enabled" value={m.enabled} set={(enabled) => patch({ enabled })} />
      <small>Saving restarts the gateway and OpenCode runtime.</small>
    </ConfirmModal>
  );
}
function Routing() {
  const source = useResource<Models>(gateway + '/models');
  const [draft, edit] = useState<Alias>();
  return (
    <Load from={source}>
      {({ models }) => (
          <Card
            title="Models & Routing"
            action={
              <div class="row">
                <CatalogButton />
                <Button disabled={locked()} onClick={() => edit(blank)}>
                  Create Alias
                </Button>
              </div>
            }
          >
            <DataTable
              rows={models}
              columns={[
                [
                  'Alias',
                  (m) => (
                    <>
                      <code>{m.alias}</code>
                      {!m.enabled && <Pill>Disabled</Pill>}
                    </>
                  ),
                ],
                ['Runtime', (m) => m.runtime + ' · ' + m.provider],
                ['Upstream', (m) => m.upstream_model || 'Unbound'],
                ['Class', (m) => m.data_class],
                ['Timeout', (m) => m.timeout_sec + ' s'],
                [
                  'Daily budget',
                  (m) => (m.daily_budget_usd ? '$' + m.daily_budget_usd : 'Uncapped'),
                ],
                ['Fallback', (m) => m.fallback_alias || 'None'],
                [
                  'Manage',
                  (m) => (
                    <div class="row">
                      <Button disabled={locked()} onClick={() => edit(m)}>
                        Edit
                      </Button>
                      <Action
                        danger
                        label="Delete"
                        change={{ path: gateway + '/models/' + m.alias, method: 'DELETE' }}
                      >
                        Delete {m.alias} and reload runtimes?
                      </Action>
                    </div>
                  ),
                ],
              ]}
            />
            {draft && <ModelForm initial={draft} models={models} close={() => edit(undefined)} />}
          </Card>
      )}
    </Load>
  );
}
