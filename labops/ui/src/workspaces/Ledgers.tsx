import { useEffect, useState } from 'preact/hooks';
import { Markdown } from './Markdown';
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
  const query =
    filter === 'Failed' ? 'status=failed' : 'source=' + (filter === 'AI Runs' ? 'ai' : filter.toLowerCase());
  const result = useResource<Queue>(
    paths.jobs + '?page_size=8&page=' + page + '&' + query,
    active ? 10000 : 0,
  );
  return (
    <Card title={active ? 'Active jobs' : 'Job history'} action={<small>{result.data?.timezone}</small>}>
      <Filters
        values={
          active
            ? ['All', 'Backups', 'Cassetto', 'AI Runs']
            : ['All', 'Backups', 'Cassetto', 'AI Runs', 'Failed']
        }
        selected={filter}
        onSelect={(v) => {
          set(v);
          go(1);
        }}
      />
      {result.data?.ai_unavailable && <p role="status">AI runs are temporarily unavailable.</p>}
      <Load from={result}>
        {(q) => (
          <>
            <DataTable
              rows={active ? q.active : q.history}
              search={false}
              empty={active ? 'No active jobs' : 'No jobs found'}
              columns={[
                [
                  'Operation',
                  (j) => (
                    <>
                      <b>{j.operation}</b>
                      <small>
                        {j.source === 'ai' ? 'AI' : j.source} · {j.trigger}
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
                    j.status === 'queued' ? (
                      '—'
                    ) : active ? (
                      <Timer start={j.started_at} />
                    ) : (
                      <code>{duration(j.duration_ms)}</code>
                    ),
                  (j) => j.duration_ms,
                ],
                [
                  'Size / Tokens',
                  (j) => (
                    <code>
                      {j.source === 'ai'
                        ? j.tokens_in == null && j.tokens_out == null
                          ? '—'
                          : `${j.tokens_in ?? '—'} in / ${j.tokens_out ?? '—'} out`
                        : bytes(j.size_bytes)}
                    </code>
                  ),
                  (j) => j.size_bytes ?? (j.tokens_in ?? 0) + (j.tokens_out ?? 0),
                ],
                [
                  'Actions',
                  (j) => (
                    <div class="row">
                      <Button onClick={() => show(j)}>Details</Button>
                      {active && (j.source === 'backups' || j.source === 'ai') && (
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
      {job?.source === 'ai' && <AIRunOutput job={job} close={() => show(undefined)} />}
      {job && job.source !== 'ai' && (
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
type OpenCodeEvent = {
  type: string;
  status?: string;
  tool?: string;
  permission?: string;
  target?: string;
  message?: string;
  error_name?: string;
  status_code?: number;
  attempt?: number;
  next?: number;
  action?: { reason?: string; provider?: string; title?: string; message?: string; label?: string };
};

type AIRun = {
  id: number;
  status: string;
  duration_ms: number | null;
  requested_model: string | null;
  model_used: string | null;
  provider?: string;
  execution_mode?: string | null;
  fallback_triggered?: boolean;
  fallback_reason: string | null;
  tokens_in: number | null;
  tokens_out: number | null;
  opencode_session_id?: string;
  opencode_last_event?: OpenCodeEvent;
  mcp_profile_name?: string;
  mcp_tools_used: string[];
  context_sources_used: string[];
  output_text: string | null;
  error_text: string | null;
};

function AIRunOutput({ job, close }: { job: Job; close: () => void }) {
  const run = useResource<AIRun>(
    paths.jobs + '/' + job.id,
    ['queued', 'running'].includes(job.status) ? 5000 : 0,
  );
  return (
    <SlideDrawer title={'AI run #' + job.id.slice(3)} close={close}>
      <Load from={run}>
        {(r) => (
          <>
            <div class="row">
              <Status value={r.status} />
              <span>{job.operation}</span>
              <code>{r.duration_ms == null ? '—' : duration(r.duration_ms)}</code>
            </div>
            <dl class="ai-run-details">
              <dt>Model used</dt>
              <dd><code>{r.model_used ?? '—'}</code></dd>
              {r.requested_model && r.model_used !== r.requested_model && (
                <><dt>Requested model</dt><dd><code>{r.requested_model}</code></dd></>
              )}
              <dt>Provider</dt>
              <dd><code>{r.provider || '—'}</code></dd>
              {(r.execution_mode || job.execution_mode) && (
                <><dt>Execution mode</dt><dd><code>{r.execution_mode || job.execution_mode}</code></dd></>
              )}
              <dt>Tokens</dt>
              <dd><code>{r.tokens_in ?? '—'} in / {r.tokens_out ?? '—'} out</code></dd>
              {r.opencode_session_id && (
                <><dt>OpenCode session</dt><dd><code>{r.opencode_session_id}</code></dd></>
              )}
              {(r.opencode_session_id || r.mcp_profile_name) && (
                <><dt>Tool profile</dt><dd>{r.mcp_profile_name ? <code>{r.mcp_profile_name}</code> : 'None'}</dd></>
              )}
              {r.opencode_session_id && (
                <>
                  <dt>Tools used</dt>
                  <dd>{r.mcp_tools_used?.length ? <code>{r.mcp_tools_used.join(', ')}</code> : 'None'}</dd>
                </>
              )}
              <dt>Context sources</dt>
              <dd>{r.context_sources_used?.length ? <code>{r.context_sources_used.join(', ')}</code> : 'None'}</dd>
              <dt>Fallback</dt>
              <dd>{r.fallback_triggered ? 'Triggered' : 'Not triggered'}</dd>
              {r.opencode_last_event && (
                <><dt>OpenCode event</dt><dd><OpenCodeRunEvent event={r.opencode_last_event} /></dd></>
              )}
            </dl>
            {r.fallback_reason && <pre class="warn">{r.fallback_reason}</pre>}
            {r.error_text && <pre role="alert">{r.error_text}</pre>}
            {r.output_text && <Markdown text={r.output_text} />}
            {!r.error_text && !r.output_text && (
              <p>
                {['queued', 'running'].includes(r.status) ? 'Waiting for output.' : 'No output recorded.'}
              </p>
            )}
          </>
        )}
      </Load>
    </SlideDrawer>
  );
}

function OpenCodeRunEvent({ event }: { event: OpenCodeEvent }) {
  const { type, status, tool, permission, target, message, error_name, status_code, attempt, next, action } = event;
  const details = [
    error_name,
    status_code ? 'HTTP ' + status_code : '',
    attempt == null ? '' : 'Attempt ' + attempt,
    next == null ? '' : 'Retry at ' + new Date(next).toLocaleString(),
  ].filter(Boolean);
  return (
    <>
      <code>{[type, status, tool, permission, target].filter(Boolean).join(' · ')}</code>
      {details.length > 0 && <div>{details.join(' · ')}</div>}
      {message && <div>{message}</div>}
      {action && (
        <div>
          {[action.provider, action.title || action.label || action.reason, action.message]
            .filter((value) => value && value !== message)
            .join(' · ')}
        </div>
      )}
    </>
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
