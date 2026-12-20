import { useState } from 'preact/hooks';
import { locked, paths, useResource, type Change } from '../api';
import { Button, Commit, DataTable, Field, Load, SlideDrawer } from '../design/Primitives';
import { cloudProviders, gateway, providerTitles, type Item, type Models } from './Providers';

export function CatalogButton() {
  const [open, show] = useState(false);
  return (
    <>
      <Button onClick={() => show(true)}>Model Catalog / Whitelist</Button>
      {open && <Browse close={() => show(false)} />}
    </>
  );
}

type Review = (title: string, change: Change) => void;
function Whitelist({ item, enabled, review }: { item: Item; enabled: string[]; review: Review }) {
  if (!item.free) return <>Paid</>;
  const pinned = enabled.includes(item.id);
  const label = pinned ? 'Disable' : 'Enable';
  return (
    <div class="row">
      {item.pinnedStatus && <small>{item.pinnedStatus} · Pinned</small>}
      <Button
        disabled={locked()}
        onClick={() =>
          review(label + ' ' + item.id, {
            path: paths.ai + 'opencode/pins',
            method: 'PUT',
            body: { model: item.id, pinned: !pinned },
          })
        }
      >
        {label}
      </Button>
    </div>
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
            ['Context', (m) => m.context_length ? m.context_length.toLocaleString() : '—'],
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
function Browse({ close }: { close: () => void }) {
  const [id, selectProvider] = useState('opencode');

  const list = useResource<Item[]>(paths.ai + id + '/models'),
    models = useResource<Models>(gateway + '/models');
  const items = list.data ?? [];
  const missingPins: Item[] =
    id === 'opencode' && (list.data != null || list.error)
      ? (models.data?.native_free ?? [])
          .filter((pin) => !items.some((item) => item.id === pin))
          .map((id) => ({
            id,
            context_length: 0,
            free: true,
            runnable: false,
            pinnedStatus: list.error ? 'Unavailable' : 'Deprecated',
          }))
      : [];
  const browse = missingPins.length ? { ...list, data: [...items, ...missingPins] } : list;
  const [filter, set] = useState('All'),
    [pending, confirm] = useState<{ title: string; change: Change }>(),
    [busy, wait] = useState(false);
  const review: Review = (title, change) => confirm({ title, change });
  const reset = () => confirm(undefined);

  return (
    <SlideDrawer title="Model Catalog / Whitelist" close={close} busy={busy}>
      {pending && (
        <>
          <h3>{pending.title}</h3>
          {id === 'opencode' && <small>Saving updates the whitelist and restarts OpenCode.</small>}
          <Commit change={pending.change} discard={busy ? undefined : reset} done={reset} onBusy={wait} />
        </>
      )}
      <div hidden={!!pending}>
        <label>
          Provider
          <select
            value={id}
            onChange={(e) => {
              selectProvider(e.currentTarget.value);
              set('All');
            }}
          >
            {Object.entries(providerTitles).map(([key, label]) => (
              <option key={key} value={key}>
                {label}
              </option>
            ))}
          </select>
        </label>
        {id === 'opencode' && <p>{models.data?.native_free.length || 0} enabled · free models only</p>}
        {['openrouter', 'opencode'].includes(id) && (
          <Field label="Price" disabled={false} value={filter} set={set} options={['All', 'Free', 'Paid']} />
        )}
        <Load from={browse}>
          {(items) =>
            cloudProviders.includes(id) ? (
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
                  ['Context', (m) => m.context_length ? m.context_length.toLocaleString() : '—'],
                  [
                    'Access',
                    (m) =>
                      id === 'opencode' ? (
                        <Load from={models}>
                          {(v) => <Whitelist review={review} item={m} enabled={v.native_free} />}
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
