import { useEffect, useState } from 'preact/hooks';
import { paths, useResource } from '../api';
import type { AuditRow, Job, Queue } from '../types';
import {
  Action,
  Button,
  bytes,
  Card,
  DataTable,
  duration,
  Filters,
  Load,
  Pager,
  SlideDrawer,
  stamp,
  Status,
} from '../design/Primitives';

export function formatJobError(raw: string): string {
  const counts = new Map<string, number>();
  for (const part of raw.split(',')) {
    const msg = part.trim();
    if (!msg) continue;
    counts.set(msg, (counts.get(msg) ?? 0) + 1);
  }
  return Array.from(counts, ([msg, count]) => (count > 1 ? `${msg} (×${count})` : msg)).join(', ');
}

function Timer({ start }: { start: string }) {
  const [now, tick] = useState(Date.now());
  useEffect(() => {
    const id = setInterval(() => tick(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  return <code>{duration(Math.max(0, now - Date.parse(start)))}</code>;
}
export function Jobs({ tab }: { tab: string }) {
  const active = tab === 'active',
    [filter, set] = useState('All'),
    [page, go] = useState(1),
    [job, show] = useState<Job>();
  const query = filter === 'Failed' ? 'status=failed' : 'source=' + filter.toLowerCase();
  const result = useResource<Queue>(
    paths.jobs + '?page_size=8&page=' + page + '&' + query,
    active ? 10000 : 0,
  );
  return (
    <Card
      title={active ? 'Running queue' : 'Job history'}
      action={<small>{result.data?.timezone}</small>}
    >
      {!active && (
        <Filters
          values={['All', 'Backups', 'Cassetto', 'Failed']}
          selected={filter}
          onSelect={(v) => {
            set(v);
            go(1);
          }}
        />
      )}
      <Load from={result}>
        {(q) => (
          <>
            <DataTable
              rows={active ? q.active : q.history}
              search={false}
              empty={active ? 'No jobs running' : 'No jobs found'}
              columns={[
                [
                  'Operation',
                  (j) => (
                    <>
                      <b>{j.operation}</b>
                      <small>
                        {j.source} · {j.trigger}
                      </small>
                    </>
                  ),
                  (j) => j.operation,
                ],
                ['Status', (j) => <Status value={j.status} />],
                [
                  'Start',
                  (j) => <code>{stamp(j.started_at, q.timezone || undefined)}</code>,
                  (j) => j.started_at,
                ],
                ['End', (j) => <code>{stamp(j.ended_at, q.timezone || undefined)}</code>],
                [
                  'Duration',
                  (j) =>
                    active ? <Timer start={j.started_at} /> : <code>{duration(j.duration_ms)}</code>,
                  (j) => j.duration_ms,
                ],
                ['Size', (j) => <code>{bytes(j.size_bytes)}</code>, (j) => j.size_bytes ?? 0],
                [
                  'Actions',
                  (j) => (
                    <div class="row">
                      <Button onClick={() => show(j)}>Details</Button>
                      {active && j.source === 'backups' && (
                        <Action
                          danger
                          disabled={q.read_only}
                          label="Cancel job"
                          change={{ path: paths.jobs + '/' + j.id + '/cancel' }}
                        >
                          Stop {j.operation} ({j.id})? Incomplete work may need to be rerun.
                        </Action>
                      )}
                    </div>
                  ),
                ],
              ]}
            />
            {!active && <Pager page={page} next={page < q.total_pages} set={go} />}
          </>
        )}
      </Load>
      {job && (
        <SlideDrawer title={job.operation} close={() => show(undefined)}>
          <code>{job.id}</code>
          <Status value={job.status} />
          <p>{job.summary}</p>
          {job.error && <div role="alert">{formatJobError(job.error)}</div>}
          <code>
            {job.started_at} → {job.ended_at || 'Running'}
          </code>
          {job.worker && (
            <p>
              Worker {job.worker.name} · {stamp(job.worker.started_at)}
            </p>
          )}
        </SlideDrawer>
      )}
    </Card>
  );
}
export function formatAuditValue(value: unknown) {
  return JSON.stringify(value, null, 2) ?? '—';
}
const scopes: Record<string, string> = {
  All: '',
  Watchdog: 'watchdog',
  Backups: 'backups',
  Cassetto: 'cassetto',
  'Signal Bot': 'signal-bot',
  'AI Gateway': 'ai-control',
  Network: 'watchdog',
};
export function Audit() {
  const [filter, set] = useState('All'),
    [page, go] = useState(1);
  const network = filter === 'Network',
    size = network ? 100 : 8;
  const result = useResource<{ items: AuditRow[] }>(
    paths.audit + '?scope=' + scopes[filter] + '&page=' + page + '&page_size=' + size,
  );
  return (
    <Card title="Mutation ledger">
      <Filters
        values={Object.keys(scopes)}
        selected={filter}
        onSelect={(v) => {
          set(v);
          go(1);
        }}
      />
      {network && <small>Device changes from each batch of 100 Watchdog entries</small>}
      <Load from={result}>
        {({ items }) => (
          <>
            <DataTable
              key={page + filter}
              rows={network ? items.filter((r) => r.field.startsWith('known_devices')) : items}
              search={false}
              columns={[
                ['When', (r) => <code>{stamp(r.ts)}</code>, (r) => r.ts],
                ['Actor', (r) => r.actor, (r) => r.actor],
                ['Scope', (r) => r.scope, (r) => r.scope],
                ['Field', (r) => r.field],
                ['Reason', (r) => r.reason],
              ]}
              details={(r) => (
                <div class="split">
                  <div>
                    <b>Before</b>
                    <pre>{formatAuditValue(r.before)}</pre>
                  </div>
                  <div>
                    <b>After</b>
                    <pre>{formatAuditValue(r.after)}</pre>
                  </div>
                </div>
              )}
            />
            {network ? (
              <div class="row pager">
                <Button disabled={page <= 1} onClick={() => go(page - 1)}>
                  Newer batch
                </Button>
                Batch {page}
                <Button disabled={items.length !== size} onClick={() => go(page + 1)}>
                  Older batch
                </Button>
              </div>
            ) : (
              <Pager page={page} next={items.length === size} set={go} />
            )}
          </>
        )}
      </Load>
    </Card>
  );
}
