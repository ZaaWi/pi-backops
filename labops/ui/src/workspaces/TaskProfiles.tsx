import { useState } from 'preact/hooks';
import { locked, useResource } from '../api';
import { Action, Button, Card, ConfirmModal, DataTable, Field, Load, Pill } from '../design/Primitives';
import { gateway } from './Providers';

export const profilePath = gateway + '/profiles';

type Profile = { id: number; name: string; description: string; used_by_count: number };
export type ToolProfile = Profile & {
  allowed_tools: string[];
  max_pod_log_lines: number;
  system_instructions: string;
};
export type ContextProfile = Profile & { sources: string[] };
export type Source = { id: string; name: string; description: string; data_class: string };
type Tool = { name: string; description: string };

const empty = { id: 0, name: '', description: '', used_by_count: 0 };
const emptyTool: ToolProfile = { ...empty, allowed_tools: [], max_pod_log_lines: 0, system_instructions: '' };
const emptyContext: ContextProfile = { ...empty, sources: [] };

export function ReusableProfiles() {
  return (
    <>
      <ProfileList kind="mcp" title="Tool Profiles (MCP)" blank={emptyTool} />
      <ProfileList kind="context" title="Context Profiles" blank={emptyContext} />
    </>
  );
}

function ProfileList({
  kind,
  title,
  blank,
}: {
  kind: 'mcp' | 'context';
  title: string;
  blank: ToolProfile | ContextProfile;
}) {
  const path = profilePath + '/' + kind;
  const list = useResource<(ToolProfile | ContextProfile)[]>(path);
  const [draft, edit] = useState<ToolProfile | ContextProfile>();
  return (
    <Card
      title={title}
      action={
        <Button disabled={locked()} onClick={() => edit(blank)}>
          Create profile
        </Button>
      }
    >
      <Load from={list}>
        {(profiles) => (
          <DataTable
            rows={profiles}
            columns={[
              [
                'Profile',
                (p) => (
                  <>
                    <b>{p.name}</b>
                    <small>{p.description}</small>
                  </>
                ),
              ],
              [
                kind === 'mcp' ? 'Tools' : 'Sources',
                (p) => ('allowed_tools' in p ? p.allowed_tools : p.sources).join(', ') || 'None',
              ],
              [
                'Tasks',
                (p) => (
                  <Pill>
                    Used by {p.used_by_count} {p.used_by_count === 1 ? 'task' : 'tasks'}
                  </Pill>
                ),
              ],
              [
                'Manage',
                (p) => (
                  <div class="row">
                    <Button disabled={locked()} onClick={() => edit(p)}>
                      Edit
                    </Button>
                    <Action
                      danger
                      disabled={p.used_by_count > 0}
                      label="Delete"
                      change={{ path: path + '/' + p.id, method: 'DELETE' }}
                    >
                      Delete {p.name}?
                    </Action>
                  </div>
                ),
              ],
            ]}
          />
        )}
      </Load>
      {draft && <ProfileEditor initial={draft} path={path} close={() => edit(undefined)} />}
    </Card>
  );
}

function ProfileEditor({
  initial,
  path,
  close,
}: {
  initial: ToolProfile | ContextProfile;
  path: string;
  close: () => void;
}) {
  const [form, set] = useState(initial);
  const editing = form.id !== 0;
  const tool = 'allowed_tools' in form ? form : undefined;
  const hasLogs = tool?.allowed_tools.includes('get_pod_logs');
  const { used_by_count, ...profile } = form;
  const body = tool
    ? {
        ...profile,
        allowed_tools: tool.allowed_tools,
        max_pod_log_lines: tool.max_pod_log_lines,
        system_instructions: tool.system_instructions,
      }
    : {
        id: form.id,
        name: form.name,
        description: form.description,
        sources: 'sources' in form ? form.sources : [],
      };
  return (
    <ConfirmModal
      title={(editing ? 'Edit ' : 'Create ') + (tool ? 'Tool Profile' : 'Context Profile')}
      close={close}
      disabled={
        !/^[a-z][a-z0-9_]{0,31}$/.test(form.name) ||
        form.name === 'none' ||
        form.description.length > 512 ||
        (!!tool &&
          (tool.system_instructions.length > 512 ||
            (!!hasLogs &&
              (!Number.isInteger(tool.max_pod_log_lines) ||
                tool.max_pod_log_lines < 1 ||
                tool.max_pod_log_lines > 100))))
      }
      change={{ path: path + (editing ? '/' + form.id : ''), method: editing ? 'PUT' : 'POST', body }}
    >
      <Field
        label="Name"
        value={form.name}
        set={(name) => set({ ...form, name })}
        help="Lowercase letters, digits and underscores."
      />
      <Field
        label="Description"
        value={form.description}
        set={(description) => set({ ...form, description })}
      />
      {tool ? (
        <>
          <ToolPicker
            picked={tool.allowed_tools}
            set={(allowed_tools) =>
              set({
                ...tool,
                allowed_tools,
                max_pod_log_lines: allowed_tools.includes('get_pod_logs') ? tool.max_pod_log_lines || 50 : 0,
              })
            }
          />
          {hasLogs && (
            <Field
              label="Maximum pod log lines"
              type="number"
              min={1}
              max={100}
              value={tool.max_pod_log_lines}
              set={(value) => set({ ...tool, max_pod_log_lines: Number(value) })}
            />
          )}
          <label>
            System Instructions <small>Optional operating rules. Up to 512 characters.</small>
            <textarea
              rows={2}
              maxLength={512}
              value={tool.system_instructions}
              onInput={(e) => set({ ...tool, system_instructions: e.currentTarget.value })}
            />
          </label>
        </>
      ) : (
        'sources' in form && (
          <ContextPicker picked={form.sources} set={(sources) => set({ ...form, sources })} />
        )
      )}
    </ConfirmModal>
  );
}

function ToolPicker({ picked, set }: { picked: string[]; set: (list: string[]) => void }) {
  const list = useResource<Tool[]>(profilePath + '/mcp/tools');
  return (
    <Load from={list}>
      {(tools) => (
        <Members
          label="Allowed tools"
          picked={picked}
          set={set}
          items={tools.map((t) => ({ id: t.name, label: t.name, description: t.description }))}
        />
      )}
    </Load>
  );
}

function ContextPicker({ picked, set }: { picked: string[]; set: (list: string[]) => void }) {
  const list = useResource<Source[]>(gateway + '/context-sources');
  return (
    <Load from={list}>
      {(sources) => (
        <Members
          label="Sources"
          picked={picked}
          set={set}
          items={sources.map((s) => ({
            id: s.id,
            label: s.name + ' · Class ' + s.data_class,
            description: s.description,
          }))}
        />
      )}
    </Load>
  );
}

function Members({
  label,
  picked,
  set,
  items,
}: {
  label: string;
  picked: string[];
  set: (list: string[]) => void;
  items: { id: string; label: string; description?: string }[];
}) {
  const unavailable = picked
    .filter((id) => !items.some((item) => item.id === id))
    .map((id) => ({ id, label: id + ' (Unavailable)', description: undefined }));
  return (
    <fieldset>
      <legend>{label}</legend>
      {[...items, ...unavailable].map((item) => (
        <label class="row" key={item.id} title={item.description}>
          <input
            type="checkbox"
            checked={picked.includes(item.id)}
            onChange={(e) =>
              set(e.currentTarget.checked ? [...picked, item.id] : picked.filter((id) => id !== item.id))
            }
          />
          {item.label}
        </label>
      ))}
    </fieldset>
  );
}
