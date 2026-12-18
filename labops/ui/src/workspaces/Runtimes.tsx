import { gateway, type Alias, type Models, type Item, type Profile } from './Providers';
import { Markdown } from './Markdown';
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
const gatewayTabs = { models: 'Models & Routing', tasks: 'AI Tasks', history: 'Run History' };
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
  const bot = tab === 'signal-bot',
    tabs = bot ? signalTabs : gatewayTabs,
    active = Object.hasOwn(tabs, sub) ? sub : Object.keys(tabs)[0];
  return (
    <>
      <TabBar base={'runtimes/' + tab} active={active} tabs={tabs} />
      {bot ? (
        <Signal sub={active} />
      ) : active === 'history' ? (
        <History />
      ) : (
        <Routing sub={active} />
      )}
    </>
  );
}

type Task = {
  enabled?: boolean;
  id: number;
  name: string;
  runner?: string;
  execution_mode: string;
  delivery: string;
  prompt: string;
  context_sources: string[];
  model: string;
  class: string;
  cron?: string;
  event?: string;
  timeout_seconds: number;
};
type Run = {
  requested_model: string;
  fallback_triggered: boolean;
  fallback_reason: string;
  context_sources_used: string[];
  tokens_in: number | null;
  tokens_out: number | null;
  id: number;
  task_id: number;
  status: string;
  trigger: string;
  created_at: string;
  duration_ms: number | null;
  model_used: string | null;
  output_text: string | null;
  error_text: string | null;
  opencode_session_id?: string;
};

function duration(ms: number | null) {
  if (ms == null) return '—';
  return ms < 1000 ? ms + ' ms' : (ms / 1000).toFixed(2) + ' s';
}

function RunOutput({ id, close }: { id: number; close: () => void }) {
  const run = useResource<Run>(gateway + '/runs/' + id);
  return (
    <SlideDrawer title={'Run #' + id + ' output'} close={close}>
      <Load from={run}>
        {(r) => (
          <>
            <div class="row">
              <Pill>{r.status}</Pill>
              <span>{duration(r.duration_ms)}</span>
            </div>
            <Trace r={r} />
            {r.opencode_session_id && <p>OpenCode session <code>{r.opencode_session_id}</code></p>}
            {r.fallback_reason && <pre class="warn">{r.fallback_reason}</pre>}
            {r.error_text && <pre>{r.error_text}</pre>}
            {r.output_text && <Markdown text={r.output_text} />}
            {!r.output_text && !r.error_text && <p>No output was recorded for this run.</p>}
          </>
        )}
      </Load>
    </SlideDrawer>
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
  const fallbacks = models
    .filter(
      (x) =>
        x.enabled &&
        !x.fallback_alias &&
        x.alias !== m.alias &&
        x.data_class <= m.data_class &&
        (m.runtime === 'opencode' || x.runtime !== 'opencode'),
    )
    .map((x) => x.alias);
  return (
    <ConfirmModal
      title={edit ? 'Edit Alias' : 'Create Alias'}
      close={close}
      disabled={
        !m.alias ||
        !m.upstream_model ||
        m.timeout_sec < 1 ||
        m.timeout_sec > 900 ||
        m.daily_budget_usd < 0 ||
        (!!m.fallback_alias && !fallbacks.includes(m.fallback_alias))
      }
      change={{
        path: gateway + '/models' + (edit ? '/' + initial.alias : ''),
        method: edit ? 'PUT' : 'POST',
        body: m,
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
        options={m.runtime === 'litellm' ? ['openrouter', 'nvidia'] : [m.runtime]}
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
        set={(v) => patch({ timeout_sec: +v })}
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
        value={m.fallback_alias || none}
        set={(v) => patch({ fallback_alias: v === none ? null : v })}
      />
      <Toggle label="Enabled" value={m.enabled} set={(enabled) => patch({ enabled })} />
      <small>Saving restarts the gateway and OpenCode runtime.</small>
    </ConfirmModal>
  );
}
function Routing({ sub }: { sub: string }) {
  const source = useResource<Models>(gateway + '/models');
  const [draft, edit] = useState<Alias>();
  return (
    <Load from={source}>
      {({ models }) =>
        sub === 'tasks' ? (
          <Tasks models={models} />
        ) : (
          <Card
            title="Models & Routing"
            action={
              <Button disabled={locked()} onClick={() => edit(blank)}>
                Create Alias
              </Button>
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
        )
      }
    </Load>
  );
}
type Source = { id: string; name: string; description: string; data_class: string };
const newTask: Task = {
  id: 0,
  name: '',
  model: '',
  execution_mode: 'chat',
  class: 'B',
  prompt: '',
  timeout_seconds: 120,
  delivery: 'history',
  context_sources: [],
};
const modes: Record<string, string> = {
  chat: 'Chat (LiteLLM / Ollama)',
  agent: 'Agent (OpenCode)',
};
const delivery: Record<string, string> = {
  history: 'Save only',
  signal: 'Signal only',
  both: 'Save + Signal',
};
function TaskForm({
  initial,
  models,
  close,
}: {
  initial: Task;
  models: Alias[];
  close: () => void;
}) {
  const [t, set] = useState(initial),
    edit = t.id !== 0;
  const update = (v: Partial<Task>) => set({ ...t, ...v });
  const sources = useResource<Source[]>(gateway + '/context-sources');
  const allowed = models.filter(
    (m) =>
      m.enabled &&
      m.data_class <= t.class &&
      (t.execution_mode === 'agent' || m.runtime !== 'opencode') &&
      (t.class !== 'A' || m.runtime === 'ollama'),
  );
  const { runner, ...body } = t;
  return (
    <ConfirmModal
      title={edit ? 'Edit Task' : 'Create Task'}
      close={close}
      disabled={
        !t.name.trim() ||
        !t.prompt.trim() ||
        !allowed.some((m) => m.alias === t.model) ||
        !Number.isInteger(t.timeout_seconds) ||
        t.timeout_seconds < 1 ||
        t.timeout_seconds > 900
      }
      change={{
        path: gateway + '/tasks' + (edit ? '/' + t.id : ''),
        method: edit ? 'PUT' : 'POST',
        body,
      }}
    >
      <Field label="Task name" value={t.name} set={(name) => update({ name })} />
      <Field
        label="Data Class"
        value={t.class}
        options={['A', 'B', 'C']}
        set={(v) =>
          update({
            class: v,
            context_sources: [],
            model: '',
            ...(v === 'A' ? { execution_mode: 'chat', delivery: 'history' } : {}),
          })
        }
      />
      <label>
        Execution Mode
        <select
          value={t.execution_mode}
          onChange={(e) => update({ execution_mode: e.currentTarget.value, model: '' })}
        >
          {Object.keys(modes)
            .filter((k) => t.class !== 'A' || k === 'chat')
            .map((k) => (
              <option value={k}>{modes[k]}</option>
            ))}
        </select>
      </label>
      <label>
        Model
        <select value={t.model} onChange={(e) => update({ model: e.currentTarget.value })}>
          <option value="">Choose approved model</option>
          {allowed.map((m) => (
            <option value={m.alias}>
              {m.alias} · {m.upstream_model}
            </option>
          ))}
        </select>
      </label>
      <fieldset>
        <legend>Context Sources</legend>
        <Load from={sources}>
          {(rows) =>
            rows
              .filter((s) => s.data_class >= t.class)
              .map((s) => (
                <label class="row">
                  <input
                    type="checkbox"
                    checked={t.context_sources.includes(s.id)}
                    onChange={(e) =>
                      update({
                        context_sources: e.currentTarget.checked
                          ? [...t.context_sources, s.id]
                          : t.context_sources.filter((id) => id !== s.id),
                      })
                    }
                  />
                  {s.name} · {s.description}
                </label>
              ))
          }
        </Load>
        {t.class !== 'A' && <small>Selected telemetry may be sent to a cloud provider.</small>}
      </fieldset>
      <label>
        Delivery
        <select value={t.delivery} onChange={(e) => update({ delivery: e.currentTarget.value })}>
          {Object.keys(delivery)
            .filter((k) => t.class !== 'A' || k === 'history')
            .map((k) => (
              <option value={k}>{delivery[k]}</option>
            ))}
        </select>
      </label>
      {t.delivery !== 'history' && (
        <small>Signal uses the recipients configured in Watchdog.</small>
      )}
      <Field label="Prompt" type="longtext" value={t.prompt} set={(prompt) => update({ prompt })} />
      <Field
        label="Timeout (s)"
        type="number"
        value={t.timeout_seconds}
        set={(v) => update({ timeout_seconds: +v })}
      />
      <Field label="Cron (UTC)" value={t.cron} set={(cron) => update({ cron })} />
      <Field label="Event" value={t.event} set={(event) => update({ event })} />
    </ConfirmModal>
  );
}
function Trace({ r }: { r: Run }) {
  return (
    <div>
      <code>
        {r.requested_model || '—'} → {r.model_used || '—'}
      </code>{' '}
      {r.fallback_triggered && <Pill tone="warn">Fallback</Pill>}
      <div>
        <small>
          {r.tokens_in ?? '—'} in · {r.tokens_out ?? '—'} out ·{' '}
          {r.context_sources_used?.join(', ') || 'No context'}
        </small>
      </div>
    </div>
  );
}
function Tasks({ models }: { models: Alias[] }) {
  const [draft, edit] = useState<Task>();
  const [status, filter] = useState('Enabled');
  const tasks = useResource<Task[]>(gateway + '/tasks');
  return (
    <>
      <Card
        title="AI Tasks"
        action={
          <Button disabled={locked()} onClick={() => edit(newTask)}>
            Create Task
          </Button>
        }
      >
        {draft && <TaskForm models={models} initial={draft} close={() => edit(undefined)} />}
        <Filters values={['Enabled', 'Disabled', 'All']} selected={status} onSelect={filter} />
        <Load from={tasks}>
          {(rows) => (
            <DataTable
              rows={rows.filter(
                (t) => status === 'All' || (t.enabled !== false) === (status === 'Enabled'),
              )}
              columns={[
                [
                  'Task',
                  (t) => (
                    <>
                      #{t.id} {t.name} {t.enabled === false && <Pill>Disabled</Pill>}
                    </>
                  ),
                ],
                [
                  'Model',
                  (t) =>
                    t.model +
                    ' · ' +
                    t.execution_mode +
                    ' · ' +
                    t.class +
                    ' · ' +
                    delivery[t.delivery],
                ],
                [
                  'Triggers',
                  (t) =>
                    [t.cron && t.cron + ' UTC', t.event].filter(Boolean).join(' · ') || 'Manual',
                ],
                [
                  'Manage',
                  (t) => (
                    <div class="row">
                      <Button disabled={locked()} onClick={() => edit(t)}>
                        Edit
                      </Button>
                      {t.enabled === false ? (
                        <Action
                          label="Enable"
                          change={{ path: gateway + '/tasks/' + t.id + '/enable' }}
                        >
                          Enable {t.name}?
                        </Action>
                      ) : (
                        <>
                          {' '}
                          <Action
                            label="Run"
                            change={{ path: gateway + '/tasks/' + t.id + '/run' }}
                          >
                            Queue {t.name}?
                          </Action>
                          <Action
                            danger
                            label="Disable"
                            change={{ method: 'DELETE', path: gateway + '/tasks/' + t.id }}
                          >
                            Disable future runs of {t.name}?
                          </Action>
                        </>
                      )}
                      <Action
                        danger
                        label="Delete"
                        change={{
                          method: 'DELETE',
                          path: gateway + '/tasks/' + t.id + '/permanent',
                        }}
                      >
                        Permanently delete {t.name}? Completed runs will remain in history.
                      </Action>
                    </div>
                  ),
                ],
              ]}
            />
          )}
        </Load>
      </Card>
    </>
  );
}
function History() {
  const [selected, view] = useState<number>();
  const tasks = useResource<Task[]>(gateway + '/tasks'),
    runs = useResource<Run[]>(gateway + '/runs', 10000);
  return (
    <>
      <Card title="Run History">
        <Load from={runs}>
          {(rows) => (
            <DataTable
              rows={rows}
              columns={[
                ['Run', (r) => '#' + r.id],
                [
                  'Task',
                  (r) => tasks.data?.find((t) => t.id === r.task_id)?.name || '#' + r.task_id,
                ],
                ['Created', (r) => new Date(r.created_at).toLocaleString()],
                ['Trigger', (r) => r.trigger],
                ['Routing', (r) => <Trace r={r} />],
                ['Duration', (r) => duration(r.duration_ms)],
                ['Status', (r) => <Pill>{r.status}</Pill>],
                [
                  'Manage',
                  (r) =>
                    ['queued', 'running'].includes(r.status) ? (
                      <Action
                        danger
                        label="Cancel"
                        change={{ path: gateway + '/runs/' + r.id + '/cancel' }}
                      >
                        Cancel run #{r.id}?
                      </Action>
                    ) : (
                      <Button
                        aria-label={'View output for run #' + r.id}
                        onClick={() => view(r.id)}
                      >
                        View
                      </Button>
                    ),
                ],
              ]}
            />
          )}
        </Load>
      </Card>
      {selected != null && <RunOutput id={selected} close={() => view(undefined)} />}
    </>
  );
}
