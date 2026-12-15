import { useState } from 'preact/hooks';
import { paths, useResource } from '../api';
import type {
  AuditRow,
  Metric,
  NodeInfo,
  Overview,
  Queue,
  Routes,
  Schedule,
  Service,
  Summary,
  Workload,
} from '../types';
import {
  Action,
  Bar,
  bytes,
  Card,
  Copy,
  DataTable,
  Filters,
  Load,
  num,
  Pill,
  stamp,
  StatStrip,
  Status,
} from '../design/Primitives';

function Node({ node: n, metrics, compact }: { node: NodeInfo; metrics: Metric[]; compact?: boolean }) {
  const m = metrics?.find((x) => x.name === n.name);
  return (
    <div class={'stack ' + (compact ? 'line' : 'card')}>
      <div class="row spread">
        <h3>{n.name}</h3>
        <Status value={n.ready ? 'Ready' : 'Not ready'} />
      </div>
      {!compact && (
        <>
          <p>
            {n.os} · {n.arch} · {n.version}
          </p>
          <code>
            {n.capacity?.cpu} CPUs · Load 1m {num(m?.load1)}
          </code>
        </>
      )}
      <div class={compact ? 'trio' : 'stack'}>
        <Bar label="CPU" value={m?.cpu_pct} />
        <Bar label="RAM" value={m?.ram.used_pct} />
        <Bar label="Root disk" value={m?.disk.used_pct} />
      </div>
      {!compact && (
        <>
          <code>
            RAM {num(m?.ram.used_gib)} / {num(m?.ram.total_gib)} GiB
            <br />
            Disk {num(m?.disk.used_gib)} / {num(m?.disk.total_gib)} GiB
            <br />
            24h delta {bytes(m?.disk_delta_24h_bytes)}
          </code>
          <small>{m?.errors?.join(' · ')}</small>
        </>
      )}
    </div>
  );
}
export function Alarms({ summary, compact = false }: { summary: Summary; compact?: boolean }) {
  const alarms = summary.watchdog.active_alarms || [];
  if (!summary.sampled_at) return <p>Awaiting telemetry</p>;
  if (summary.age_sec > 90) return <p>Telemetry stale · last sample {stamp(summary.sampled_at)}</p>;
  const unavailable = summary.watchdog.counts?.unavailable;
  if (!alarms.length)
    return <p>No alarms firing{unavailable ? ' · ' + unavailable + ' readings unavailable' : ''}</p>;
  if (!compact)
    return (
      <DataTable
        rows={alarms}
        columns={[
          ['Severity', (r) => <Status value={r.severity} />, (r) => r.severity],
          ['Source', (r) => r.entity || r.rule_id],
          ['Summary', (r) => r.summary],
        ]}
      />
    );
  return (
    <div>
      {alarms.slice(0, 3).map((a) => (
        <div class="line row">
          <Status value={a.severity} />
          <span class="grow">{a.summary || a.entity}</span>
        </div>
      ))}
      {alarms.length > 3 && <small>+ {alarms.length - 3} more</small>}
    </div>
  );
}
export function Pulse() {
  const inventory = useResource<Overview>(paths.overview, 30000),
    summary = useResource<Summary>(paths.summary, 30000);
  const jobs = useResource<Queue>(paths.jobs + '?page_size=5', 30000),
    audit = useResource<{ items: AuditRow[] }>(paths.audit + '?page_size=5', 30000);
  const s = summary.data,
    v = s?.cassetto;
  const events = [
    ...[...(jobs.data?.active || []), ...(jobs.data?.history || [])].map((j) => ({
      ts: j.ended_at || j.started_at,
      text: j.source + ' · ' + j.operation,
      status: j.status,
    })),
    ...(audit.data?.items || []).map((a) => ({
      ts: a.ts,
      text: a.scope + ' · ' + a.field,
      status: a.actor,
    })),
  ]
    .sort((a, b) => Date.parse(b.ts) - Date.parse(a.ts))
    .slice(0, 5);
  return (
    <Load from={inventory}>
      {(o) => {
        const nodes = o.nodes || [],
          work = o.workloads || [];
        return (
          <>
            {o.warnings?.length > 0 && (
              <details>
                <summary>Partial inventory · {o.warnings.length} warnings</summary>
                {o.warnings.map((w) => (
                  <p>
                    {w.namespace} {w.message}
                  </p>
                ))}
              </details>
            )}
            <StatStrip
              items={[
                ['Nodes', nodes.filter((x) => x.ready).length + ' / ' + nodes.length, 'Ready'],
                [
                  'Workloads',
                  work.filter((x) => x.ready >= x.desired).length + ' / ' + work.length,
                  'At desired replicas',
                ],
                [
                  'Active Alarms',
                  s?.sampled_at && !(s.age_sec > 90) ? s.watchdog.active_alarms?.length || 0 : '—',
                  'Watchdog',
                ],
                [
                  'Storage & Sync',
                  v?.reachable ? (v.cloud_connected ? 'Connected' : 'Offline') : '—',
                  v?.reachable ? v.staged + ' staged · ' + v.errors + ' errors' : 'Status unavailable',
                ],
              ]}
            />
            <div class="split">
              <Card title="Cluster Nodes" action={<a href="#/compute">Compute →</a>}>
                {nodes.slice(0, 2).map((n) => (
                  <Node node={n} metrics={s?.nodes || []} compact />
                ))}
                {!nodes.length && <p>No nodes reported</p>}
              </Card>
              <Card title="Active Alarms" action={<a href="#/watchdog">Watchdog →</a>}>
                <Load from={summary}>{(x) => <Alarms summary={x} compact />}</Load>
              </Card>
            </div>
            <Card title="Recent Activity" action={<a href="#/jobs/history">Run history →</a>}>
              <div>
                {events.map((e) => (
                  <div class="row line">
                    <code>{stamp(e.ts)}</code>
                    <span class="grow">{e.text}</span>
                    <Status value={e.status} />
                  </div>
                ))}
                {!events.length && <p>No activity available</p>}
                {(jobs.error || audit.error) && <small>{jobs.error || audit.error}</small>}
              </div>
            </Card>
          </>
        );
      }}
    </Load>
  );
}
const api = '/api/v2/compute/';
function Workloads() {
  const [ns, set] = useState('All'),
    source = useResource<Workload[]>(api + 'workloads', 30000);
  return (
    <Card title="Workloads">
      <Filters
        values={['All', 'backops', 'database', 'dimora', 'llm-router', 'pi-mix', 'monitoring']}
        selected={ns}
        onSelect={set}
      />
      <Load from={source}>
        {(rows) => (
          <DataTable
            key={ns}
            rows={rows.filter((w) => ns === 'All' || w.namespace === ns)}
            columns={[
              [
                'Workload',
                (w) => (
                  <>
                    <b>{w.name}</b>
                    <small>
                      {w.namespace} · {w.kind}
                    </small>
                  </>
                ),
                (w) => w.name,
              ],
              [
                'Images',
                (w) =>
                  w.images?.map((img) => {
                    const short = img.split('/').pop()!.split('@').pop()!;
                    return (
                      <div class="row">
                        <code>
                          {short.length > 26 ? short.slice(0, 12) + '…' + short.slice(-10) : short}
                        </code>
                        <Copy value={img} />
                      </div>
                    );
                  }),
              ],
              [
                'Ready',
                (w) => (
                  <Pill tone={w.ready >= w.desired ? 'good' : 'warn'}>
                    {w.ready}/{w.desired}
                  </Pill>
                ),
                (w) => w.ready,
              ],
              [
                'Rollout',
                (w) =>
                  w.kind === 'deployments' &&
                  w.namespace === 'llm-router' &&
                  ['litellm', 'opencode'].includes(w.name) ? (
                    <>
                      <small>RBAC · granted</small>
                      <Action
                        label="Restart Rollout"
                        change={{ path: api + w.kind + '/' + w.namespace + '/' + w.name + '/restart' }}
                      >
                        Restart {w.namespace}/{w.name}? Replicas will be replaced.
                      </Action>
                    </>
                  ) : (
                    <Pill>RBAC · read only</Pill>
                  ),
              ],
            ]}
          />
        )}
      </Load>
    </Card>
  );
}
function schedule(cron: string) {
  const [m, h, d, month, day] = cron.split(' ');
  if (d === '*' && month === '*' && day === '*' && /^\d+$/.test(m)) {
    if (h === '*') return 'Hourly at minute ' + m;
    if (/^\d+$/.test(h)) return 'Daily at ' + h.padStart(2, '0') + ':' + m.padStart(2, '0');
  }
  return cron;
}
function RoutesView() {
  const routes = useResource<Routes>(api + 'routes'),
    services = useResource<Service[]>(api + 'services');
  return (
    <Card title="Service directory">
      <Load from={services}>
        {(list) => (
          <Load from={routes}>
            {(ing) => (
              <DataTable
                rows={[
                  ...list.map((x) => ({
                    name: x.name,
                    ns: x.namespace,
                    type: x.type,
                    address: x.clusterIP,
                    ports: x.ports?.join(', '),
                  })),
                  ...(ing.items || []).flatMap((x) =>
                    (x.spec.rules || []).map((r) => ({
                      name: x.metadata.name,
                      ns: x.metadata.namespace,
                      type: 'Ingress',
                      address: r.host,
                      ports: '—',
                    })),
                  ),
                ]}
                columns={[
                  ['Service', (x) => x.name, (x) => x.name],
                  ['Namespace', (x) => x.ns, (x) => x.ns],
                  ['Type', (x) => x.type, (x) => x.type],
                  ['Endpoint', (x) => <code>{x.address}</code>],
                  ['Ports', (x) => x.ports],
                ]}
              />
            )}
          </Load>
        )}
      </Load>
    </Card>
  );
}
function Schedules() {
  return (
    <Card title="CronJobs">
      <Load from={useResource<Schedule[]>(api + 'cronjobs')}>
        {(list) => (
          <DataTable
            rows={list}
            columns={[
              [
                'CronJob',
                (x) => (
                  <>
                    {x.name}
                    <small>{x.namespace}</small>
                  </>
                ),
                (x) => x.name,
              ],
              [
                'Schedule',
                (x) => (
                  <>
                    {schedule(x.schedule)}
                    <small>{x.schedule}</small>
                  </>
                ),
              ],
              ['Last scheduled', (x) => <code>{stamp(x.lastScheduleTime)}</code>],
              ['State', (x) => <Status value={x.suspended ? 'Suspended' : 'Active'} />],
              [
                'Control',
                (x) =>
                  ['database/postgres-backup', 'llm-router/iot-report'].includes(
                    x.namespace + '/' + x.name,
                  ) ? (
                    <Action
                      label={x.suspended ? 'Resume' : 'Suspend'}
                      change={{
                        path:
                          api +
                          'cronjobs/' +
                          x.namespace +
                          '/' +
                          x.name +
                          '/' +
                          (x.suspended ? 'resume' : 'suspend'),
                      }}
                    >
                      {x.name} · {schedule(x.schedule)}
                    </Action>
                  ) : (
                    <Pill>RBAC · read only</Pill>
                  ),
              ],
            ]}
          />
        )}
      </Load>
    </Card>
  );
}
function Nodes() {
  return (
    <Load from={useResource<{ items: NodeInfo[]; metrics: Metric[] }>(api + 'nodes', 30000)}>
      {(x) => (
        <div class="split">
          {x.items?.map((n) => (
            <Node node={n} metrics={x.metrics} />
          ))}
        </div>
      )}
    </Load>
  );
}
export function Compute({ tab }: { tab: string }) {
  return tab === 'nodes' ? (
    <Nodes />
  ) : tab === 'workloads' ? (
    <Workloads />
  ) : tab === 'routes' ? (
    <RoutesView />
  ) : (
    <Schedules />
  );
}
