import { useId, useState } from 'preact/hooks';
import { locked, useResource } from '../api';
import { Action, Button, Card, ConfirmModal, DataTable, Field, Load, Pill } from '../design/Primitives';
import { gateway } from './Providers';

export const profilePath = gateway + '/profiles';

type Profile = { id: number; name: string; description: string; used_by_count: number };
export type ToolProfile = Profile & {
  allowed_tools: string[];
  max_pod_log_lines: number;
};
export type ContextProfile = Profile & { sources: string[] };
export type Source = { id: string; name: string; description: string; data_class: string };
type Tool = { name: string; description: string; annotations?: { readOnlyHint?: boolean } };

const empty = { id: 0, name: '', description: '', used_by_count: 0 };
const emptyTool: ToolProfile = { ...empty, allowed_tools: [], max_pod_log_lines: 0 };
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
  const { id, name, description } = form;
  const body = tool
    ? { id, name, description, allowed_tools: tool.allowed_tools, max_pod_log_lines: tool.max_pod_log_lines }
    : { id, name, description, sources: 'sources' in form ? form.sources : [] };
  return (
    <ConfirmModal
      title={(editing ? 'Edit ' : 'Create ') + (tool ? 'Tool Profile' : 'Context Profile')}
      close={close}
      disabled={
        !/^[a-z][a-z0-9_]{0,31}$/.test(form.name) ||
        form.name === 'none' ||
        form.description.length > 512 ||
        (!!tool &&
          !!hasLogs &&
          (!Number.isInteger(tool.max_pod_log_lines) ||
            tool.max_pod_log_lines < 1 ||
            tool.max_pod_log_lines > 100))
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
          items={tools.map((t) => ({
            id: t.name,
            label: t.name,
            description: t.description,
            group: toolGroup(t.name),
            badge: t.annotations?.readOnlyHint ? 'Read-only' : undefined,
          }))}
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
            label: s.name,
            group: s.id.split('.')[0],
            badge: 'Class ' + s.data_class,
            description: s.description,
          }))}
        />
      )}
    </Load>
  );
}

function toolGroup(name: string) {
  const domain = name.replace(/^get_/, '').split(/[_.]/)[0];
  if (domain === 'pod' || domain === 'logs') return 'logs';
  if (domain === 'cudy' || domain === 'network') return 'network';
  if (domain === 'watchdog' || domain === 'cluster') return 'cluster';
  return domain;
}

type Member = { id: string; label: string; group: string; description?: string; badge?: string };

function Members({
  label,
  picked,
  set,
  items,
}: {
  label: string;
  picked: string[];
  set: (list: string[]) => void;
  items: Member[];
}) {
  const [search, setSearch] = useState('');
  const title = useId();
  const query = search.trim().toLowerCase();
  const unavailable = picked
    .filter((id) => !items.some((item) => item.id === id))
    .map((id) => ({ id, label: id, group: 'Unavailable', description: 'Missing from the current catalog.' }));
  const groups = new Map<string, Member[]>();
  for (const item of [...items, ...unavailable]) {
    if (![item.id, item.label, item.description, item.group].some((value) => value?.toLowerCase().includes(query))) {
      continue;
    }
    const group = groups.get(item.group) ?? [];
    group.push(item);
    groups.set(item.group, group);
  }
  return (
    <section class="profile-members" aria-labelledby={title}>
      <strong id={title}>{label}</strong>
      <input
        type="search"
        aria-label={'Filter ' + label.toLowerCase()}
        placeholder={'Filter ' + label.toLowerCase()}
        value={search}
        onInput={(e) => setSearch(e.currentTarget.value)}
      />
      <div class="profile-member-list">
        {groups.size === 0 && <small>No matches.</small>}
        {[...groups].sort(([a], [b]) => a.localeCompare(b)).map(([group, members]) => {
          const ids = members.map((item) => item.id);
          return (
            <div key={group}>
              <div class="profile-member-group">
                <strong>{group}</strong>
                <button type="button" disabled={ids.every((id) => picked.includes(id))}
                  aria-label={'Select all visible ' + group + ' entries'}
                  onClick={() => set([...new Set([...picked, ...ids])])}>
                  Select all
                </button>
                <button type="button" disabled={!ids.some((id) => picked.includes(id))}
                  aria-label={'Clear visible ' + group + ' entries'}
                  onClick={() => set(picked.filter((id) => !ids.includes(id)))}>
                  Clear
                </button>
              </div>
              {members.map((item) => (
                <label class="profile-member" key={item.id}>
                  <input
                    type="checkbox"
                    checked={picked.includes(item.id)}
                    onChange={(e) =>
                      set(e.currentTarget.checked ? [...picked, item.id] : picked.filter((id) => id !== item.id))
                    }
                  />
                  <span>
                    <code>{item.label}</code>
                    {item.description && <small>{item.description}</small>}
                  </span>
                  {item.badge && <Pill>{item.badge}</Pill>}
                </label>
              ))}
            </div>
          );
        })}
      </div>
    </section>
  );
}
