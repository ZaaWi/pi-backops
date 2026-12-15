import { useState } from 'preact/hooks';
import { locked, paths, useResource } from '../api';
import type { Client, Cycle, Devices, Known, WAN } from '../types';
import {
  Action,
  Bar,
  Button,
  bytes,
  Card,
  ConfirmModal,
  DataTable,
  Field,
  Load,
  num,
  stamp,
  StatStrip,
  Status,
  Toggle,
} from '../design/Primitives';

function Billing({ cycle: c }: { cycle: Cycle }) {
  const night = c.night_window,
    used = c.billable_bytes ?? c.closed_billable_bytes ?? c.used_bytes;
  return (
    <div class="stack">
      <div class="row spread">
        <b>{c.label || c.id}</b>
        <code>
          {stamp(c.start_ts)} – {stamp(c.end_ts)}
        </code>
      </div>
      <Bar
        label={bytes(used) + ' of ' + bytes(c.allowance_bytes)}
        value={used != null && c.allowance_bytes ? (100 * used) / c.allowance_bytes : null}
      />
      <div class="split">
        <div>
          <small>24h pace / safe daily budget</small>
          <code>
            {bytes(c.recent_24h_pace_bytes_day)} / {bytes(c.safe_daily_budget_bytes)}
          </code>
        </div>
        <div>
          <small>Night Window</small>
          {night.enabled ? (
            <>
              {night.mode === 'zero_rated' ? 'Zero-rated' : 'Separate pool'} · {night.start_time}–
              {night.end_time}
            </>
          ) : (
            'Off'
          )}
        </div>
      </div>
      <small>
        {c.forecast_status} · {num(c.days_remaining)} days remaining · {num(c.coverage_pct)}% coverage ·{' '}
        {c.usage_source || 'No source'}
      </small>
    </div>
  );
}
function Link() {
  return (
    <Load from={useResource<WAN>('/api/v2/network/cudy', 15000)}>
      {(w) => (
        <Card
          title="Cudy LT18"
          action={
            <Status value={w.connected == null ? 'Unknown' : w.connected ? 'Online' : 'Offline'} />
          }
        >
          <StatStrip
            items={[
              ['LTE band', w.band ?? '—', 'Cellular'],
              [
                'Aggregation',
                w.ca_active == null ? '—' : w.ca_active ? 'Active' : 'Off',
                'Carrier aggregation',
              ],
              [
                'Quota',
                num(w.quota.used_pct) + '%',
                num(w.quota.used_gib) + ' / ' + num(w.quota.cap_gib) + ' GiB',
              ],
              ['Sample age', num(w.age_sec) + ' s', 'Router telemetry'],
            ]}
          />
          <div class="row">
            {Object.entries(w.signal || {}).map(([name, v]) => (
              <code>
                {name} {num(v)}
              </code>
            ))}
          </div>
          {(w.error || w.quota.error) && <p>{w.error || w.quota.error}</p>}
        </Card>
      )}
    </Load>
  );
}
function AddDevice() {
  const [show, open] = useState(false),
    [mac, setMac] = useState(''),
    [name, setName] = useState('');
  return (
    <>
      <Button disabled={locked()} onClick={() => open(true)}>
        Add trusted device
      </Button>
      {show && (
        <ConfirmModal
          title="Add trusted device"
          disabled={!mac || !name.trim()}
          close={() => {
            open(false);
            setName('');
            setMac('');
          }}
          change={{ path: paths.devices, body: { mac, name, watch_presence: false } }}
        >
          <Field label="MAC address" value={mac} set={setMac} />
          <Field label="Friendly name" value={name} set={setName} />
        </ConfirmModal>
      )}
    </>
  );
}
type Row = { mac: string; client?: Client; known?: Known };
function Registry({ data }: { data: Devices }) {
  const [names, edit] = useState<Record<string, string>>({}),
    [watch, set] = useState<Row>();
  const rows = new Map<string, Row>();
  for (const c of data.clients || []) rows.set(c.mac, { client: c, mac: c.mac });
  for (const k of Object.values(data.known_devices || {}))
    rows.set(k.mac, { ...rows.get(k.mac), known: k, mac: k.mac });
  return (
    <Card title="Trusted network devices" action={<AddDevice />}>
      {data.clients_error && <p>{data.clients_error}</p>}
      <DataTable
        rows={[...rows.values()]}
        columns={[
          [
            'Device',
            (r) => (
              <>
                <code>{r.mac}</code>
                <small>
                  {r.client?.hostname} {r.client?.ip}
                </small>
              </>
            ),
            (r) => r.mac,
          ],
          [
            'Link',
            ({ client: c }) =>
              c ? (
                <>
                  <Status value="Online" /> {c.connection_label || 'LAN'}
                  <small>
                    <code>{c.mbps == null ? '—' : num(c.mbps * 1000) + ' kbps'}</code>
                  </small>
                </>
              ) : (
                <Status value={data.clients_error ? 'Unknown' : 'Offline'} />
              ),
          ],
          ['Trust', (r) => <Status value={r.known ? 'Trusted' : 'Unknown'} />, (r) => Number(!!r.known)],
          [
            'Friendly name',
            ({ mac, known: k, client: c }) => {
              const name = names[mac] ?? k?.name ?? c?.hostname ?? '';
              return (
                <div class="row">
                  <input
                    aria-label={'Name for ' + mac}
                    value={name}
                    disabled={locked()}
                    onInput={(e) => edit({ ...names, [mac]: e.currentTarget.value })}
                  />
                  <Action
                    label={k ? 'Rename' : 'Trust'}
                    disabled={!name.trim() || k?.name === name}
                    change={{
                      path: paths.devices + (k ? '/' + mac : ''),
                      method: k ? 'PUT' : 'POST',
                      body: { mac, name, watch_presence: k?.watch_presence ?? false },
                    }}
                  >
                    {mac} · {name}
                  </Action>
                </div>
              );
            },
          ],
          [
            'Presence Watch',
            (r) => (
              <Toggle
                label="Watch join/leave"
                value={!!r.known?.watch_presence}
                disabled={!r.known}
                set={() => set(r)}
              />
            ),
          ],
          [
            'Registry',
            (r) =>
              r.known && (
                <Action
                  danger
                  label="Forget"
                  change={{ path: paths.devices + '/' + r.mac, method: 'DELETE' }}
                >
                  Remove trust for {r.known.name}?
                </Action>
              ),
          ],
        ]}
      />
      {watch?.known && (
        <ConfirmModal
          title="Change presence watch"
          close={() => set(undefined)}
          change={{
            path: paths.devices + '/' + watch.mac,
            method: 'PUT',
            body: { ...watch.known, watch_presence: !watch.known.watch_presence },
          }}
        >
          {watch.known.watch_presence ? 'Stop' : 'Start'} watching {watch.known.name}?
        </ConfirmModal>
      )}
    </Card>
  );
}
function DeviceList() {
  return (
    <Load from={useResource<Devices>(paths.devices, 20000)}>{(data) => <Registry data={data} />}</Load>
  );
}
function Cycles({ wan }: { wan: boolean }) {
  return (
    <Load
      from={useResource<{ active_cycle: Cycle | null; cycles: Cycle[] }>(
        '/api/v2/network/cycles',
        60000,
      )}
    >
      {(d) => (
        <>
          <Card title="Active cycle" action={<small>Africa/Tripoli</small>}>
            {d.active_cycle ? <Billing cycle={d.active_cycle} /> : <p>No active cycle</p>}
          </Card>
          {!wan && (
            <Card title="Historical cycles">
              <DataTable
                rows={d.cycles.filter((x) => x.id !== d.active_cycle?.id)}
                details={(c) => <Billing cycle={c} />}
                columns={[
                  ['Cycle', (c) => c.label || c.id, (c) => c.start_ts],
                  ['Start', (c) => <code>{stamp(c.start_ts)}</code>],
                  ['Allowance', (c) => bytes(c.allowance_bytes)],
                  [
                    'Billable',
                    (c) => bytes(c.billable_bytes ?? c.closed_billable_bytes ?? c.used_bytes),
                  ],
                  ['Night', (c) => bytes(c.night_bytes ?? c.closed_night_bytes)],
                ]}
              />
            </Card>
          )}
        </>
      )}
    </Load>
  );
}
export function Network({ tab }: { tab: string }) {
  return tab === 'devices' ? (
    <DeviceList />
  ) : (
    <>
      {tab === 'wan' && <Link />}
      <Cycles wan={tab === 'wan'} />
    </>
  );
}
