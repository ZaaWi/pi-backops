import { useState } from 'preact/hooks';
import { locked, useResource, paths } from '../api';
import {
  Action,
  Button,
  Card,
  ConfirmModal,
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
function LiveStats() {
  const stats = useResource<Stats>(paths.ai + 'openrouter/stats', 60000);
  return (
    <Load from={stats}>
      {(s) => (
        <div>
          <h4>Live stats</h4>
          <p>
            Credits {s.credits == null ? 'unavailable' : '$' + s.credits} · Usage ${s.usage} · Limit{' '}
            {s.limit == null ? 'unlimited' : '$' + s.limit}{' '}
            {s.limit_remaining != null && ' · $' + s.limit_remaining + ' left'}
          </p>
          {s.credit_error && <small>Credits unavailable · {s.credit_error}</small>}
          <p>
            Local runs · {s.requests} requests · {s.errors} errors · {s.tokens_in} in /{' '}
            {s.tokens_out} out
          </p>
        </div>
      )}
    </Load>
  );
}
function Whitelist({ item, models }: { item: Item; models: Alias[] }) {
  const approved = models.filter((m) => m.provider === 'opencode' && m.upstream_model === item.id);
  if (!item.free) return <>Paid</>;
  if (approved.length)
    return (
      <>
        {approved.map((m) => (
          <Action
            label={(m.enabled ? 'Disable ' : 'Enable ') + m.alias}
            change={{
              path: gateway + '/models/' + m.alias,
              method: 'PUT',
              body: { ...m, enabled: !m.enabled },
            }}
          >
            Change native model access for {m.alias}?
          </Action>
        ))}
      </>
    );
  return (
    <Action
      label="Allow"
      change={{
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
      }}
    >
      Add {item.id} to the OpenCode whitelist?
    </Action>
  );
}
function Browse({ id, close }: { id: string; close: () => void }) {
  const list = useResource<Item[]>(paths.ai + id + '/models'),
    models = useResource<Models>(gateway + '/models');
  const [filter, set] = useState('All');
  return (
    <SlideDrawer title={titles[id] + ' models'} close={close}>
      {id === 'opencode' && (
        <p>Whitelist · {models.data?.native_free.join(', ') || 'No approved models'}</p>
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
        {(items) => (
          <DataTable
            rows={items.filter((m) => filter === 'All' || m.free === (filter === 'Free'))}
            columns={[
              ['Model', (m) => <code>{m.id}</code>],
              ['Context', (m) => m.context_length?.toLocaleString() || '—'],
              [
                'Access',
                (m) =>
                  id === 'opencode' ? (
                    <Load from={models}>{(v) => <Whitelist item={m} models={v.models} />}</Load>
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
        )}
      </Load>
    </SlideDrawer>
  );
}
function ProviderCard({ p }: { p: Provider }) {
  const [key, edit] = useState(''),
    [drawer, show] = useState('');
  const close = () => {
    edit('');
    show('');
  };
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
            Save / Rotate Key
          </Button>
        )}
        <Action label="Test Connection" disabled={!p.configured} change={{ path: path + '/check' }}>
          Verify {titles[p.id]} access?
        </Action>
        <Button onClick={() => show('models')}>
          {p.id === 'opencode' ? 'Browse Models & Edit Whitelist' : 'Browse Models'}
        </Button>
      </div>
      {drawer === 'key' && (
        <ConfirmModal
          title={'Save / Rotate ' + titles[p.id] + ' Key'}
          disabled={!key.trim()}
          close={close}
          change={{ method: 'PUT', path: path + '/key', body: { key: key.trim() } }}
        >
          <Field label="API key" type="password" value={key} set={edit} />
          <p>Rotating a key restarts LiteLLM. Test the connection after saving.</p>
        </ConfirmModal>
      )}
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
