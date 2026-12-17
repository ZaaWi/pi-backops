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
const gatewayTabs = { models: 'Models', tasks: 'AI Tasks' };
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
      {bot ? <Signal sub={active} /> : <Routing sub={active} />}
    </>
  );
}

const gateway = '/api/v2/runtimes/ai-gateway';
type Models = { aliases: string[]; native_free: string[] | null };
type Task = {
  id: number;
  name: string;
  runner: string;
  model: string;
  class: string;
  cron?: string;
  event?: string;
  timeout_seconds: number;
};
type Run = {
  id: number;
  task_id: number;
  status: string;
  trigger: string;
  created_at: string;
  duration_ms: number | null;
  model_used: string | null;
  output_text: string | null;
  error_text: string | null;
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
            <code>{r.model_used || 'Model unavailable'}</code>
            {r.error_text && <pre>{r.error_text}</pre>}
            {r.output_text && <pre>{r.output_text}</pre>}
            {!r.output_text && !r.error_text && <p>No output was recorded for this run.</p>}
          </>
        )}
      </Load>
    </SlideDrawer>
  );
}

function Routing({ sub }: { sub: string }) {
  const models = useResource<Models>(gateway + '/models');
  const [selected, select] = useState('');
  return (
    <>
      <Card title={sub === 'tasks' ? 'AI Tasks' : 'Approved models'}>
        <Load from={models}>
          {({ aliases, native_free }) => {
            const ids = [...aliases, ...(native_free ?? []).map((id) => 'opencode/' + id)];
            return (
              <>
                {sub === 'tasks' ? (
                  <Button
                    disabled={locked() || !ids.length}
                    onClick={() => select(ids.includes('local-private') ? 'local-private' : ids[0])}
                  >
                    Create task
                  </Button>
                ) : (
                  <DataTable
                    rows={ids}
                    search={false}
                    columns={[
                      ['Model', (id) => <code>{id}</code>],
                      ['Access', (id) => policy(id)],
                      [
                        'Tasks',
                        (id) => (
                          <Button disabled={locked()} onClick={() => select(id)}>
                            Create task
                          </Button>
                        ),
                      ],
                    ]}
                  />
                )}
                {selected && <NewTask initial={selected} models={ids} close={() => select('')} />}
              </>
            );
          }}
        </Load>
      </Card>
      {sub === 'tasks' && <Tasks />}
    </>
  );
}

function policy(id: string) {
  if (id.startsWith('opencode/')) return 'Agent only · B/C';
  return id.startsWith('local-')
    ? 'Local chat · A/B/C · Agent · B/C'
    : 'Hybrid chat or agent · B/C';
}

function NewTask({
  initial,
  models,
  close,
}: {
  initial: string;
  models: string[];
  close: () => void;
}) {
  const [name, setName] = useState(''),
    [prompt, setPrompt] = useState(''),
    [model, setModel] = useState(initial),
    [runner, setRunner] = useState(initial.startsWith('opencode/') ? 'agent' : 'chat'),
    [classification, setClass] = useState(initial.startsWith('local-') ? 'A' : 'B'),
    [timeout, setTimeout] = useState('60'),
    [cron, setCron] = useState(''),
    [event, setEvent] = useState('');
  const local = classification === 'A';
  const allowed = models.filter((id) =>
    local ? id.startsWith('local-') : runner === 'agent' || !id.startsWith('opencode/'),
  );
  const chosen = allowed.includes(model) ? model : allowed[0];
  return (
    <ConfirmModal
      title="Create task"
      close={close}
      disabled={
        !chosen ||
        !name.trim() ||
        !prompt.trim() ||
        !Number.isInteger(+timeout) ||
        +timeout < 1 ||
        +timeout > 900
      }
      change={{
        path: gateway + '/tasks',
        body: {
          name: name.trim(),
          prompt,
          model: chosen,
          class: classification,
          runner: local ? 'chat' : runner,
          timeout_seconds: +timeout,
          cron: cron.trim(),
          event: event.trim(),
        },
      }}
    >
      <Field label="Task name" value={name} set={setName} />
      <Field
        label="Data class"
        options={['A', 'B', 'C']}
        value={classification}
        set={setClass}
        help="Class A stays on local chat. Agents can access cloud services."
      />
      <Field
        label="Runner"
        options={local ? ['chat'] : ['chat', 'agent']}
        value={local ? 'chat' : runner}
        set={setRunner}
      />
      <Field label="Model" options={allowed} value={chosen} set={setModel} />
      <Field
        label="Prompt"
        type="longtext"
        value={prompt}
        set={setPrompt}
        help="Stored in PostgreSQL. Keep credentials out of prompts."
      />
      <Field
        label="Timeout (seconds)"
        type="number"
        min={1}
        max={900}
        value={timeout}
        set={setTimeout}
      />
      <Field label="Cron (UTC, optional)" placeholder="0 8 * * *" value={cron} set={setCron} />
      <Field label="Event (optional)" value={event} set={setEvent} />
    </ConfirmModal>
  );
}

function Tasks() {
  const [selected, view] = useState<number>();
  const tasks = useResource<Task[]>(gateway + '/tasks'),
    runs = useResource<Run[]>(gateway + '/runs', 10000);
  return (
    <>
      <Card title="Enabled tasks">
        <Load from={tasks}>
          {(rows) => (
            <DataTable
              rows={rows}
              columns={[
                ['Task', (t) => '#' + t.id + ' ' + t.name],
                ['Model', (t) => t.model + ' · ' + t.runner + ' · ' + t.class],
                [
                  'Triggers',
                  (t) =>
                    [t.cron && t.cron + ' UTC', t.event].filter(Boolean).join(' · ') || 'Manual',
                ],
                [
                  'Manage',
                  (t) => (
                    <div class="row">
                      <Action label="Run" change={{ path: gateway + '/tasks/' + t.id + '/run' }}>
                        Queue {t.name}?
                      </Action>
                      <Action
                        danger
                        label="Disable"
                        change={{ method: 'DELETE', path: gateway + '/tasks/' + t.id }}
                      >
                        Disable future runs of {t.name}?
                      </Action>
                    </div>
                  ),
                ],
              ]}
            />
          )}
        </Load>
      </Card>
      <Card title="Run history">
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
                ['Model used', (r) => r.model_used || '—'],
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
                      <Button aria-label={'View output for run #' + r.id} onClick={() => view(r.id)}>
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
