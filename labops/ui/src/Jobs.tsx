import { useEffect, useRef, useState } from 'preact/hooks';
import { api } from './api';
import { errorMessage } from './Backups';
import { formatBytes, jobDuration } from './Shared';
import type { JobRecord, JobsPage } from './types';

const labels = { all: 'All', backups: 'Backups', cassetto: 'Cassetto', failed: 'Failed' };
const tones = { succeeded: 'ok', failed: 'bad', partial: 'warn', running: 'live', cancelled: 'neutral' };

function Elapsed({ ms }: { ms: number }) {
  const [elapsed, setElapsed] = useState(ms);
  useEffect(() => {
    const start = Date.now();
    setElapsed(ms);
    const timer = window.setInterval(() => setElapsed(ms + Date.now() - start), 1000);
    return () => window.clearInterval(timer);
  }, [ms]);
  return <>{jobDuration(elapsed)}</>;
}

export function Jobs({ filter, caption }: { filter: string; caption: string }) {
  const [data, setData] = useState<JobsPage>();
  const [page, setPage] = useState(1);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const request = useRef(0);

  async function refresh() {
    const id = ++request.current;
    try {
      const result = await api.jobs(filter, page);
      if (request.current !== id) return;
      if (page > result.total_pages) return setPage(result.total_pages);
      setData(result);
      setError('');
    } catch (e) {
      if (request.current === id) setError(errorMessage(e));
    }
  }
  useEffect(() => {
    void refresh();
    const timer = window.setInterval(refresh, 5000);
    return () => {
      ++request.current;
      window.clearInterval(timer);
    };
  }, [page]);

  async function run(prompt: string, action: () => Promise<unknown>, success: string) {
    if (!window.confirm(prompt)) return;
    setBusy(true);
    setNotice('');
    try {
      await action();
      setNotice(success);
    } catch (e) {
      setNotice(errorMessage(e));
    } finally {
      setBusy(false);
      void refresh();
    }
  }

  const locked = !data || busy || data.read_only || !!error;
  const zone = data?.timezone;
  const date = (value: string | null) => value ? (
    <time dateTime={value}>
      {new Date(value).toLocaleDateString('en-GB', { timeZone: zone, dateStyle: 'medium' })}
      <span className="secondary-cell">{new Date(value).toLocaleTimeString('en-GB', { timeZone: zone })}</span>
    </time>
  ) : 'In progress';

  function rows(jobs: JobRecord[], active: boolean) {
    const columns = active ? ['Job', 'Trigger', 'Status', 'Start Time', 'Elapsed', 'Control']
      : ['Job', 'Trigger', 'Status', 'Start Time', 'End Time', 'Duration', 'Size', 'Details'];
    return (
      <div className="panel-body">
        <table className={active ? undefined : "job-history"}>
          <thead><tr>{columns.map(label => <th key={label}>{label}</th>)}</tr></thead>
          <tbody>{jobs.map(j => (
            <tr key={j.id}>
              <td data-label={columns[0]} className="primary-cell">
                <span className={'job-source ' + j.source}>{labels[j.source]}</span>
                {j.operation}
                {j.worker && <small className="secondary-cell job-worker">{j.worker.name}</small>}
              </td>
              <td data-label={columns[1]}>{j.trigger}</td>
              <td data-label={columns[2]}><span className={'status-chip ' + tones[j.status]}>{j.status}</span></td>
              <td data-label={columns[3]}>{date(j.started_at)}</td>
              {!active && <td data-label={columns[4]}>{date(j.ended_at)}</td>}
              <td data-label={columns[active ? 4 : 5]} className="job-duration">{active ? <Elapsed ms={j.duration_ms} /> : jobDuration(j.duration_ms)}</td>
              {!active && <td data-label={columns[6]} className="job-size">{formatBytes(j.size_bytes)}</td>}
              {active ? <td>
                <button className="btn" disabled={locked || j.source !== 'backups'}
                  onClick={() => run('Cancel ' + j.operation + ' and all remaining tasks?',
                    () => api.cancelJob(j.id), 'Backup cancelled.')}>Cancel</button>
                {j.source === 'cassetto' && <small className="secondary-cell">Unavailable for Cassetto</small>}
              </td> : <td data-label={columns[7]} className="job-details">{j.error || j.summary || '—'}</td>}
            </tr>
          ))}</tbody>
        </table>
      </div>
    );
  }

  return (
    <div className="jobs">
      <header className="hero">
        <div>
          <p className="eyebrow">Operations</p>
          <h1>Jobs</h1>
          <p className="hero-copy">{caption}</p>
        </div>
        <div className="backup-actions">
          <button className="btn primary" disabled={locked || data?.active.some(j => j.source === 'backups')}
            onClick={() => run('Run a critical backup now?', () => api.changeBackup('run', { mode: 'critical_only' }, 'POST'), 'Critical backup requested.')}>
            Run Critical Backup
          </button>
          <button className="btn" disabled={locked || data?.active.some(j => j.source === 'cassetto')}
            onClick={() => run('Start sync now? This may use LTE data outside the night window.',
              () => api.changeCassetto('actions', { action: 'sync_now' }), 'Cassetto sync requested.')}>
            Sync Cassetto Now
          </button>
          <button className="refresh-button" onClick={refresh}>↻ Refresh</button>
        </div>
      </header>
      {error && <p role="alert">{error}</p>}
      {notice && <p role="status">{notice}</p>}
      {!data && !error && <p role="status">Loading jobs…</p>}
      {data && <>
        <div className="stats">
          {[
            ['Running', data.summary.running], ['Succeeded (24h)', data.summary.succeeded_24h],
            ['Failed (24h)', data.summary.failed_24h], ['Timezone', data.timezone],
          ].map(([title, value]) => (
            <article className="stat-card" key={title}>
              <div className="stat-label">{title}</div>
              <div className="stat-value">{value}</div>
            </article>
          ))}
        </div>
        <section className="panel">
          <header className="panel-header">
            <h2 className="panel-title">Active Jobs</h2>
            {!data.active.length && <span className="section-count">
              {filter === 'all' ? 'No active jobs running' : 'No matching active jobs'}
            </span>}
          </header>
          {data.active.length > 0 && rows(data.active, true)}
        </section>
        <section className="panel">
          <header className="panel-header">
            <h2 className="panel-title">Job History <span className="section-count">({data.total})</span></h2>
            <nav aria-label="Job filters" className="backup-actions backup-tabs">
              {Object.entries(labels).map(([id, label]) =>
                <a className="btn" key={id} aria-current={filter === id ? 'page' : undefined}
                  href={id === 'all' ? '#/jobs' : '#/jobs/' + id}>{label}</a>)}
            </nav>
          </header>
          {data.history.length ? rows(data.history, false) : <p className="empty">No matching jobs.</p>}
          <footer className="backup-actions">
            <button className="btn" disabled={busy || page <= 1} onClick={() => setPage(page - 1)}>Previous</button>
            Page {data.page} of {data.total_pages}
            <button className="btn" disabled={busy || page >= data.total_pages} onClick={() => setPage(page + 1)}>Next</button>
          </footer>
        </section>
      </>}
    </div>
  );
}
