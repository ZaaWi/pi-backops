import { useState } from 'preact/hooks';
import { catalog, locked, paths, useResource } from '../api';
import type { Alias, Gateway, Sender, State } from '../types';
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
            body: row.id ? { label: row.label, enabled: row.enabled } : { number, label: row.label },
          }}
        >
          <Field label="Label" value={row.label} set={(label) => set({ ...row, label })} />
          {row.id ? (
            <Toggle label="Enabled" value={row.enabled} set={(enabled) => set({ ...row, enabled })} />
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
const gatewayTabs = { aliases: 'Alias Routing', budget: 'Circuit Breaker & Budget' };
function group(name: string) {
  if (['mode', 'audit-content', 'self-talk', 'history-ttl-seconds', 'idle-nap-seconds'].includes(name))
    return 'identity';
  return /^(agent-|signal-|max-reply-)/.test(name) ? 'agent' : 'assistant';
}
function Signal({ sub }: { sub: string }) {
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
                          options={f.options}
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
function EditAlias({
  name,
  initial,
  close,
  save,
}: {
  name: string;
  initial: Alias;
  close: () => void;
  save: (a: Alias) => void;
}) {
  const [a, set] = useState(initial),
    local = a.data_class === 'A',
    fb = a.fallback || { enabled: false, provider: 'ollama', model: '' };
  return (
    <SlideDrawer title={name} close={close}>
      <Field
        label="Data class"
        value={a.data_class}
        options={['A', 'B', 'C']}
        disabled={initial.data_class === 'A'}
        set={(data_class) =>
          set(
            data_class === 'A'
              ? {
                  ...a,
                  data_class,
                  provider: 'ollama',
                  direction: 'local',
                  fallback: { ...fb, enabled: false },
                }
              : { ...a, data_class },
          )
        }
      />
      <Field
        label="Direction"
        value={a.direction}
        disabled={local}
        options={['local', 'cloud', 'off']}
        set={(direction) =>
          set({ ...a, direction, provider: direction === 'cloud' ? 'openrouter' : 'ollama' })
        }
      />
      <Field
        label="Provider"
        value={a.provider}
        disabled={local || a.direction === 'local'}
        options={a.direction === 'cloud' ? ['openrouter', 'nvidia'] : ['ollama', 'openrouter', 'nvidia']}
        set={(provider) => set({ ...a, provider })}
      />
      <Field label="Model" value={a.model} set={(model) => set({ ...a, model })} />
      <Field
        label="Daily budget (USD)"
        value={a.budget_daily_usd}
        type="number"
        min={0}
        step="any"
        set={(v) => set({ ...a, budget_daily_usd: Number(v) })}
      />
      <Toggle
        label="Enable fallback"
        disabled={local}
        value={fb.enabled}
        set={(enabled) =>
          set({ ...a, fallback: { provider: fb.provider || 'ollama', model: fb.model || '', enabled } })
        }
      />
      {fb.enabled && !local && (
        <>
          <Field
            label="Fallback provider"
            options={['ollama', 'openrouter', 'nvidia']}
            value={fb.provider}
            set={(provider) => set({ ...a, fallback: { ...fb, provider } })}
          />
          <Field
            label="Fallback model"
            value={fb.model}
            set={(model) => set({ ...a, fallback: { ...fb, model } })}
          />
        </>
      )}
      <Button
        class="primary"
        disabled={!a.model.trim() || (fb.enabled && !fb.model?.trim())}
        onClick={() => save(a)}
      >
        Apply to draft
      </Button>
    </SlideDrawer>
  );
}
function Routing({ sub }: { sub: string }) {
  const path = '/api/v2/runtimes/ai-gateway';
  const source = useResource<State<Gateway>>(path),
    [draft, edit] = useState<Gateway>(),
    [name, select] = useState('');
  return (
    <Load from={source}>
      {(state) => {
        const doc = draft || state.doc;
        if (!doc) return <p>{state.note || 'Routing unavailable'}</p>;
        return (
          <>
            <Card
              title={sub === 'aliases' ? 'Gateway aliases' : 'Circuit breaker'}
              action={<Pill>Rolling restart on save</Pill>}
            >
              {sub === 'aliases' ? (
                <DataTable
                  rows={Object.entries(doc.aliases)}
                  columns={[
                    ['Alias', ([n]) => <b>{n}</b>, ([n]) => n],
                    [
                      'Class',
                      ([, a]) => (
                        <Pill tone={a.data_class === 'A' ? 'good' : ''}>
                          Class {a.data_class}
                          {a.data_class === 'A' ? ' · Local only' : ''}
                        </Pill>
                      ),
                    ],
                    [
                      'Route',
                      ([, a]) => (
                        <>
                          {a.direction} · {a.provider}
                          <small>{a.model}</small>
                        </>
                      ),
                    ],
                    ['Fallback', ([, a]) => (a.fallback?.enabled ? a.fallback.model : 'Off')],
                    ['USD / day', ([, a]) => a.budget_daily_usd || 'Uncapped'],
                    [
                      'Settings',
                      ([n]) => (
                        <Button disabled={locked() || state.readOnly} onClick={() => select(n)}>
                          Edit
                        </Button>
                      ),
                    ],
                  ]}
                />
              ) : (
                <div class="fields">
                  <Toggle
                    label="Circuit breaker enabled"
                    value={doc.breaker_enabled}
                    set={(breaker_enabled) => edit({ ...doc, breaker_enabled })}
                  />
                  <Field
                    label="Daily budget (USD)"
                    type="number"
                    step="any"
                    min={0}
                    value={doc.router_budget_daily_usd}
                    set={(v) => edit({ ...doc, router_budget_daily_usd: Number(v) })}
                  />
                  <Field
                    label="Allowed failures"
                    type="number"
                    min={0}
                    max={100}
                    value={doc.breaker_allowed_fails}
                    set={(v) => edit({ ...doc, breaker_allowed_fails: Number(v) })}
                  />
                  <Field
                    label="Cooldown (seconds)"
                    type="number"
                    min={1}
                    max={86400}
                    value={doc.breaker_cooldown_seconds}
                    set={(v) => edit({ ...doc, breaker_cooldown_seconds: Number(v) })}
                  />
                </div>
              )}
              {name && (
                <EditAlias
                  name={name}
                  initial={doc.aliases[name]}
                  close={() => select('')}
                  save={(a) => {
                    edit({ ...doc, aliases: { ...doc.aliases, [name]: a } });
                    select('');
                  }}
                />
              )}
            </Card>
            {draft && (
              <MutationBar
                discard={() => edit(undefined)}
                change={{ path, method: 'PUT', body: { doc } }}
              />
            )}
          </>
        );
      }}
    </Load>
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
