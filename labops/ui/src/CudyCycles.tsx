import { useEffect, useRef, useState } from 'preact/hooks';
import { api, ApiError } from './api';
import { refreshAudit } from './store';
import type { CudyCycleLedger } from './types';

const timezone = 'Africa/Tripoli';
const gib = 2 ** 30;
const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short', timeZone: timezone });
const offsetTime = new Intl.DateTimeFormat('en-US', { timeZone: timezone, timeZoneName: 'longOffset' });
const amount = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });

function tripoliTimestamp(value: string) {
  const asUTC = new Date(`${value}Z`);
  const offset = offsetTime.formatToParts(asUTC).find(part => part.type === 'timeZoneName')?.value;
  return Date.parse(`${value}${offset?.slice(3) || '+00:00'}`) / 1000;
}

const showDate = (ts: number) => dateTime.format(ts * 1000);
const showGiB = (bytes: number) => `${amount.format(bytes / gib)} GiB`;

export function CudyCyclesCard({ readOnly }: { readOnly: boolean }) {
  const [ledger, setLedger] = useState<CudyCycleLedger>();
  const [loadError, setLoadError] = useState('');
  const [formError, setFormError] = useState('');
  const [notice, setNotice] = useState('');
  const [busy, setBusy] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null);

  useEffect(() => {
    let mounted = true;
    api.cudyCycles().then(data => {
      if (mounted) setLedger(data);
    }).catch(err => {
      if (mounted) setLoadError(err.message);
    });
    return () => { mounted = false; };
  }, []);

  const active = ledger?.active_cycle;
  const closed = ledger?.cycles.filter(cycle => cycle.end_ts != null) ?? [];

  async function renew(form: HTMLFormElement) {
    if (!ledger || busy || readOnly) return;
    const data = new FormData(form);
    const reason = String(data.get('reason') ?? '').trim();
    if (reason.length < 4) {
      setFormError('Enter an audit reason of at least four characters.');
      return;
    }
    setBusy(true);
    setFormError('');
    try {
      const start = String(data.get('start') ?? '');
      const result = await api.renewCudyCycle({
        version: ledger.version,
        allowance_gib: Number(data.get('allowance')),
        reason,
        label: String(data.get('label') ?? '').trim(),
        ...(start ? { start_ts: tripoliTimestamp(start) } : {}),
      });
      setLedger(result);
      setNotice('The new billing cycle is active.');
      dialog.current?.close();
      void refreshAudit();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
      if (err instanceof ApiError && err.status === 409) {
        dialog.current?.close();
        setNotice('Another operator changed the ledger. Review the current cycle before renewing.');
        try {
          setLedger(await api.cudyCycles());
        } catch (refreshError) {
          setLedger(undefined);
          setLoadError(String(refreshError));
        }
      }
    } finally {
      setBusy(false);
    }
  }

  return <section className="panel cycle-card" aria-label="Plan & Billing Cycles">
    <div className="panel-header">
      <h2 className="panel-title">Plan &amp; Billing Cycles</h2>
      {active && !readOnly && <button className="btn primary" onClick={() => {
        dialog.current?.querySelector('form')?.reset();
        setNotice('');
        setFormError('');
        dialog.current?.showModal();
      }}>Renew Plan / Start New Cycle</button>}
    </div>
    <div className="panel-body">
      {loadError && <p role="alert" className="control-error">{loadError}</p>}
      {notice && <p role="status">{notice}</p>}
      {!ledger && !loadError && <p>Loading billing cycles…</p>}
      {ledger && !active && <p>The cycle ledger is initializing.</p>}
      {active && <dl className="cycle-active">
        <div><dt>Active cycle</dt><dd>{active.label}</dd></div>
        <div><dt>Starts ({timezone})</dt><dd>{showDate(active.start_ts)}</dd></div>
        <div><dt>Allowance</dt><dd>{showGiB(active.allowance_bytes)}</dd></div>
      </dl>}
      {closed.length > 0 && <div className="cycle-history">
        <table aria-label="Closed billing cycles">
          <thead><tr><th scope="col">Closed cycle</th><th scope="col">Ended ({timezone})</th><th scope="col">Used / allowance</th><th scope="col">Coverage</th></tr></thead>
          <tbody>{closed.map(cycle => <tr key={cycle.id}>
            <th scope="row">{cycle.label}{cycle.notes && <small>{cycle.notes}</small>}</th>
            <td>{cycle.end_ts != null && showDate(cycle.end_ts)}</td>
            <td>{cycle.closed_used_bytes == null ? '—' : showGiB(cycle.closed_used_bytes)} / {showGiB(cycle.allowance_bytes)}</td>
            <td>{cycle.closed_coverage_pct == null ? '—' : `${amount.format(cycle.closed_coverage_pct)}%`}</td>
          </tr>)}</tbody>
        </table>
      </div>}
    </div>
    <dialog ref={dialog} className="cycle-dialog" aria-labelledby="cycle-renew-title" onCancel={e => { if (busy) e.preventDefault(); }}>
      <form onSubmit={e => { e.preventDefault(); void renew(e.currentTarget); }}>
        <h2 id="cycle-renew-title">Renew Plan / Start New Cycle</h2>
        <p>The active cycle closes at the new cycle’s start time.</p>
        <div className="settings-grid">
          <label className="setting-field"><span>Allowance (GiB)</span><input type="number" name="allowance" step="any" min="0.001" required defaultValue={active ? active.allowance_bytes / gib : ''} disabled={busy} /></label>
          <label className="setting-field"><span>Start date and time ({timezone})</span><input type="datetime-local" name="start" disabled={busy} /><small>Leave blank to start now.</small></label>
          <label className="setting-field"><span>Label (optional)</span><input name="label" disabled={busy} /></label>
          <label className="setting-field"><span>Audit reason</span><input name="reason" minLength={4} required disabled={busy} /></label>
        </div>
        {formError && <p role="alert" className="control-error">{formError}</p>}
        <div className="cycle-dialog-actions">
          <button type="button" className="btn" disabled={busy} onClick={() => dialog.current?.close()}>Cancel</button>
          <button type="submit" className="btn primary" disabled={busy}>{busy ? 'Starting cycle…' : 'Start new cycle'}</button>
        </div>
      </form>
    </dialog>
  </section>;
}
