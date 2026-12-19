import { useState } from 'preact/hooks';
import { locked, useResource } from '../api';
import {
  Action,
  Button,
  Card,
  ConfirmModal,
  DataTable,
  Field,
  Filters,
  Load,
  Pill,
} from '../design/Primitives';
import { gateway, type Alias, type Models } from './Providers';
import { profilePath, type ContextProfile, type Source, type ToolProfile } from './TaskProfiles';

export function AITasks() {
  const models = useResource<Models>(gateway + '/models');
  return <Load from={models}>{(data) => <Tasks models={data.models} />}</Load>;
}

type Task = {
  enabled?: boolean;
  id: number;
  name: string;
  runner?: string;
  execution_mode: string;
  delivery: string;
  prompt: string;
  system_instructions?: string;
  context_sources: string[] | null;
  mcp_profile_id: number | null;
  context_profile_id: number | null;
  model: string;
  class: string;
  cron?: string;
  event?: string;
  timeout_seconds: number;
};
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
  mcp_profile_id: null,
  context_profile_id: null,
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
function TaskForm({ initial, models, close }: { initial: Task; models: Alias[]; close: () => void }) {
  const [t, set] = useState(initial),
    edit = t.id !== 0;
  const update = (v: Partial<Task>) => set({ ...t, ...v });
  const sources = useResource<Source[]>(gateway + '/context-sources');
  const tools = useResource<ToolProfile[]>(profilePath + '/mcp');
  const contexts = useResource<ContextProfile[]>(profilePath + '/context');
  const legacy = t.context_sources ?? [];
  const contextPicker = (
    <label>
      Context Profile
      <select
        value={t.context_profile_id ?? (legacy.length ? 'legacy' : '')}
        onChange={(e) =>
          update({ context_profile_id: Number(e.currentTarget.value) || null, context_sources: [] })
        }
      >
        <option value="">None</option>
        {legacy.length > 0 && <option value="legacy">Existing sources ({legacy.length})</option>}
        {contexts.data
          ?.filter(
            (p) =>
              p.id === t.context_profile_id ||
              p.sources.every((id) => sources.data?.some((s) => s.id === id && s.data_class >= t.class)),
          )
          .map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        {t.context_profile_id != null && !contexts.data && (
          <option value={t.context_profile_id}>Profile #{t.context_profile_id}</option>
        )}
      </select>
      {contexts.error && <small role="alert">{contexts.error}</small>}
    </label>
  );
  const allowed = models.filter(
    (m) =>
      m.enabled &&
      m.data_class <= t.class &&
      (t.execution_mode === 'agent' || m.runtime !== 'opencode') &&
      (t.class !== 'A' || m.runtime === 'ollama'),
  );
  const { runner, ...body } = t;
  const instructionLength = Array.from(t.system_instructions ?? '').length;
  return (
    <ConfirmModal
      title={edit ? 'Edit Task' : 'Create Task'}
      close={close}
      disabled={
        !t.name.trim() ||
        !t.prompt.trim() ||
        instructionLength > 512 ||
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
            context_profile_id: null,
            mcp_profile_id: null,
            model: '',
            ...(v === 'A' ? { execution_mode: 'chat', delivery: 'history' } : {}),
          })
        }
      />
      <label>
        Execution Mode
        <select
          value={t.execution_mode}
          onChange={(e) => update({ execution_mode: e.currentTarget.value, model: '', mcp_profile_id: null })}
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
      {t.execution_mode === 'agent' ? (
        <>
          <label>
            Tool Profile (MCP)
            <select
              value={t.mcp_profile_id ?? ''}
              disabled={t.class !== 'B'}
              onChange={(e) => update({ mcp_profile_id: Number(e.currentTarget.value) || null })}
            >
              <option value="">None</option>
              {tools.data?.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
              {t.mcp_profile_id != null && !tools.data && (
                <option value={t.mcp_profile_id}>Profile #{t.mcp_profile_id}</option>
              )}
            </select>
            {tools.error && <small role="alert">{tools.error}</small>}
          </label>
          <details open={t.context_profile_id != null || legacy.length > 0}>
            <summary>Optional Turn 1 context preload</summary>
            {contextPicker}
          </details>
        </>
      ) : (
        contextPicker
      )}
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
      {t.delivery !== 'history' && <small>Signal uses the recipients configured in Watchdog.</small>}
      <details>
        <summary>System Instructions</summary>
        <label>
          <small>Optional operating rules. Limit 512 characters.</small>
          <textarea
            aria-label="System Instructions"
            rows={3}
            value={t.system_instructions ?? ''}
            onInput={(e) => update({ system_instructions: e.currentTarget.value })}
          />
        </label>
        {instructionLength > 512 && <small role="alert">System instructions exceed 512 characters.</small>}
      </details>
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
              rows={rows.filter((t) => status === 'All' || (t.enabled !== false) === (status === 'Enabled'))}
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
                  (t) => t.model + ' · ' + t.execution_mode + ' · ' + t.class + ' · ' + delivery[t.delivery],
                ],
                [
                  'Triggers',
                  (t) => [t.cron && t.cron + ' UTC', t.event].filter(Boolean).join(' · ') || 'Manual',
                ],
                [
                  'Manage',
                  (t) => (
                    <div class="row">
                      <Button disabled={locked()} onClick={() => edit(t)}>
                        Edit
                      </Button>
                      {t.enabled === false ? (
                        <Action label="Enable" change={{ path: gateway + '/tasks/' + t.id + '/enable' }}>
                          Enable {t.name}?
                        </Action>
                      ) : (
                        <>
                          {' '}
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
