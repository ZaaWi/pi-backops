import { useEffect, useRef, useState } from 'preact/hooks';
import { ApiError, api, auditReasonLength } from './api';
import { EmptyState, StatusChip } from './Shared';
import { acceptCudyCycles, cudyCycles, cudyCyclesError, readOnly, refreshAudit, refreshCudyCycles } from './store';
import type { AllowanceUnit, CudyCycle, CudyCycleLedger, NightWindow } from './types';

const zone = 'Africa/Tripoli';
const unitBytes = { GB: 1e9, GiB: 2 ** 30 };
const editorClock = new Intl.DateTimeFormat('sv-SE', {
  timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
});
const displayClock = new Intl.DateTimeFormat('en-GB', {
  timeZone: zone, dateStyle: 'medium', timeStyle: 'medium',
});
const amount = new Intl.NumberFormat('en', { maximumFractionDigits: 3 });

const forPicker = (ts: number) => editorClock.format(new Date(ts * 1000)).replace(' ', 'T');
const timestamp = (ts: number) => displayClock.format(new Date(ts * 1000));
const gib = (bytes: number) => `${amount.format(bytes / unitBytes.GiB)} GiB`;

function fromPicker(value: string): number {
  const wall = Date.parse(value + 'Z');
  if (!Number.isFinite(wall)) return NaN;
  let instant = wall;
  // Interpret the wall clock in Tripoli independently of the browser timezone.
  for (let i = 0; i < 3; i++) {
    const rendered = forPicker(instant / 1000);
    if (rendered === value) return instant / 1000;
    instant += wall - Date.parse(rendered + 'Z');
  }
  return NaN;
}

function windowText(window: NightWindow): string {
  if (!window.enabled) return 'Off';
  return `${window.start_time}–${window.end_time} ${zone} · ${window.mode === 'zero_rated' ? 'Zero-rated' : 'Separate pool'}`;
}

function WindowBadge({ window }: { window: NightWindow }) {
  return <>
    <StatusChip tone={window.enabled ? 'ok' : 'neutral'}>{windowText(window)}</StatusChip>
    {window.enabled && window.mode === 'separate_pool' && window.night_allowance_bytes !== undefined &&
      <small className="cycle-subtext">{gib(window.night_allowance_bytes)} night allowance</small>}
  </>;
}

type Action = 'add' | 'edit' | 'renew' | 'recompute' | 'delete';
type Selection = { action: 'add' } | { action: Exclude<Action, 'add'>; cycle: CudyCycle };
const titles: Record<Action, string> = {
  add: 'Add Cycle', edit: 'Edit Cycle', renew: 'Renew Plan', recompute: 'Recompute Closing Summary', delete: 'Delete Cycle',
};

function CycleDialog({ selection, ledger, close, saved }: {
  selection: Selection;
  ledger: CudyCycleLedger;
  close: () => void;
  saved: (data: CudyCycleLedger, message: string) => void;
}) {
  const { action } = selection;
  const cycle = 'cycle' in selection ? selection.cycle : undefined;
  const editFields = action === 'add' || action === 'edit' || action === 'renew';
  const [label, setLabel] = useState(cycle?.label ?? '');
  const initialStart = forPicker(action === 'edit' && cycle ? cycle.start_ts : Math.floor(Date.now() / 1000));
  const [start, setStart] = useState(initialStart);
  const [end, setEnd] = useState(cycle?.end_ts != null ? forPicker(cycle.end_ts) : '');
  const [closed, setClosed] = useState(action === 'add' ? ledger.active_cycle !== null : cycle?.end_ts != null);
  const initialUnit = cycle?.allowance_unit ?? 'GB';
  const initialAllowance = cycle ? String(cycle.allowance_bytes / unitBytes[initialUnit]) : '';
  const [allowance, setAllowance] = useState(initialAllowance);
  const [unit, setUnit] = useState<AllowanceUnit>(initialUnit);
  const [window, setWindow] = useState<NightWindow>(cycle?.night_window ??
    { enabled: false, start_time: '', end_time: '', mode: 'zero_rated' });
  const [nightAllowance, setNightAllowance] = useState(cycle?.night_window.night_allowance_bytes?.toString() ?? '');
  const [notes, setNotes] = useState(action === 'edit' ? cycle?.notes ?? '' : '');
  const [reason, setReason] = useState('');
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => { dialog.current?.showModal(); }, []);
  const startTS = action === 'edit' && cycle && start === forPicker(cycle.start_ts) ? cycle.start_ts : fromPicker(start);
  const endTS = closed
    ? cycle?.end_ts != null && end === forPicker(cycle.end_ts) ? cycle.end_ts : fromPicker(end)
    : null;
  const deletesActive = action === 'delete' && cycle?.end_ts == null;
  const stale = cudyCycles.value?.version !== ledger.version;
  const now = Math.floor(Date.now() / 1000);
  let warning = '';
  if (editFields && Number.isFinite(startTS)) {
    if (startTS > now || (endTS !== null && endTS > now)) warning = 'Cycle timestamps must be at or before the current time.';
    else if (endTS !== null && endTS <= startTS) warning = 'A closed cycle must end after it starts.';
    else if (action === 'renew' && cycle && startTS <= cycle.start_ts) warning = 'Renewal must start after the active cycle began.';
    else if (endTS === null || Number.isFinite(endTS)) {
      const overlap = ledger.cycles.find(other => other.id !== cycle?.id &&
        startTS < (other.end_ts ?? Infinity) && other.start_ts < (endTS ?? Infinity));
      if (overlap) warning = `This range overlaps ${overlap.label}.`;
    }
  }
  const windowIncomplete = window.enabled && (!window.start_time || !window.end_time || window.start_time === window.end_time);
  const poolBytes = window.mode === 'separate_pool' && nightAllowance ? Number(nightAllowance) : undefined;
  const invalidPool = poolBytes !== undefined && (!Number.isSafeInteger(poolBytes) || poolBytes <= 0);
  const invalidFields = editFields && (!Number.isFinite(startTS) || (endTS !== null && !Number.isFinite(endTS)) ||
    !label.trim() || !(Number(allowance) > 0) || windowIncomplete || invalidPool || !!warning);

  async function submit(event: Event) {
    event.preventDefault();
    if (busy || readOnly.value || stale || invalidFields || auditReasonLength(reason) < 4 || (deletesActive && !confirmed)) return;
    setBusy(true);
    setError('');
    const body: Record<string, unknown> = { version: ledger.version, reason: reason.trim() };
    if (editFields) {
      const nightWindow = { ...window, night_allowance_bytes: poolBytes };
      Object.assign(body, { label: label.trim(), start_ts: startTS, notes, night_window: nightWindow });
      if (endTS !== null) body.end_ts = endTS;
      if (action === 'add' || allowance !== initialAllowance || unit !== initialUnit) {
        body.allowance_value = allowance.replace(/^\./, '0.').replace(/\.$/, '');
        body.allowance_unit = unit;
      }
    }
    try {
      let data: CudyCycleLedger;
      switch (selection.action) {
        case 'add': data = await api.addCudyCycle(body); break;
        case 'edit': data = await api.editCudyCycle({ ...body, id: selection.cycle.id }); break;
        case 'renew': data = await api.renewCudyCycle(body); break;
        case 'recompute': data = await api.recomputeCudyCycle({ ...body, id: selection.cycle.id }); break;
        case 'delete': data = await api.deleteCudyCycle(selection.cycle.id, { ...body, confirm_no_active: confirmed }); break;
      }
      const updated = data.cycles.find(row => row.id === cycle?.id);
      let message = action === 'renew' ? 'Plan renewed.' : action === 'delete' ? 'Cycle deleted.' : 'Cycle saved.';
      if (action === 'recompute') {
        message = data.recompute_status === 'preserved' ? 'No new telemetry was available. The saved summary was kept.' :
          updated?.closed_source === 'pending_recompute' ? 'Telemetry is unavailable. Recompute is pending.' :
          updated?.closed_source === 'no_observations' ? 'No telemetry was available for this cycle.' :
          'Closing summary checked against available telemetry.';
      } else if (action === 'renew' && updated?.closed_source === 'pending_recompute') {
        message += ' The outgoing cycle’s closing summary is pending recompute.';
      }
      saved(data, message);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      if (err instanceof ApiError && err.status === 409) void refreshCudyCycles();
    } finally {
      setBusy(false);
    }
  }

  return <dialog className="cycle-dialog" ref={dialog} aria-labelledby="cycle-dialog-title" onCancel={event => { event.preventDefault(); if (!busy) close(); }}>
    <h2 id="cycle-dialog-title">{titles[action]}</h2>
    {action === 'renew' && <p className="cycle-renew-summary">
      Closes <strong>{cycle?.label}</strong> at <strong>{Number.isFinite(startTS) ? `${timestamp(startTS)} ${zone}` : 'the selected date and time'}</strong> and starts a new cycle immediately.
    </p>}
    {action === 'delete' && <p>Delete <strong>{cycle?.label}</strong> from the billing ledger?</p>}
    {action === 'recompute' && <p>Refresh the recorded usage and coverage for <strong>{cycle?.label}</strong> using retained pi-mix telemetry.</p>}
    <form onSubmit={event => void submit(event)}>
      <fieldset disabled={busy || readOnly.value} className="cycle-fields">
        {editFields && <>
          <label className="setting-field wide">Label<input type="text" required value={label} onInput={e => setLabel(e.currentTarget.value)} /></label>
          {action === 'add' && <label className="setting-field wide">Cycle status
            <select value={closed ? 'closed' : 'active'} onChange={e => setClosed(e.currentTarget.value === 'closed')}>
              <option value="active" disabled={ledger.active_cycle !== null}>Active</option><option value="closed">Closed</option>
            </select>
          </label>}
          <label className="setting-field">Start · {zone}
            <input type="datetime-local" required value={start} onInput={e => setStart(e.currentTarget.value)} />
          </label>
          {closed && <label className="setting-field">End · {zone}
            <input type="datetime-local" required value={end} onInput={e => setEnd(e.currentTarget.value)} />
          </label>}
          <div className="cycle-field-pair wide">
            <label className="setting-field">Allowance
              <input type="number" required min="0" step="any" value={allowance} onInput={e => setAllowance(e.currentTarget.value)} />
            </label>
            <label className="setting-field">Unit
              <select value={unit} onChange={e => setUnit(e.currentTarget.value as AllowanceUnit)}><option>GB</option><option>GiB</option></select>
            </label>
          </div>
          <fieldset className="cycle-night-fields wide">
            <legend>Night / Free Window</legend>
            <label className="cycle-checkbox"><input type="checkbox" checked={window.enabled}
              onChange={e => setWindow({ ...window, enabled: e.currentTarget.checked })} /> Enable daily window · {zone}</label>
            {window.enabled && <>
              <div className="cycle-field-pair">
                <label className="setting-field">From<input type="time" required value={window.start_time} onInput={e => setWindow({ ...window, start_time: e.currentTarget.value })} /></label>
                <label className="setting-field">To<input type="time" required value={window.end_time} onInput={e => setWindow({ ...window, end_time: e.currentTarget.value })} /></label>
              </div>
              <label className="setting-field">Mode
                <select value={window.mode} onChange={e => setWindow({ ...window, mode: e.currentTarget.value as NightWindow['mode'] })}>
                  <option value="zero_rated">Zero-rated · Excluded from main quota</option>
                  <option value="separate_pool">Separate pool · Recorded separately</option>
                </select>
              </label>
              {window.mode === 'separate_pool' && <label className="setting-field">Night allowance in bytes (optional)
                <input type="number" min="1" step="1" value={nightAllowance} onInput={e => setNightAllowance(e.currentTarget.value)} />
              </label>}
            </>}
          </fieldset>
          <label className="setting-field wide">Notes<textarea rows={2} value={notes} onInput={e => setNotes(e.currentTarget.value)} /></label>
        </>}
        {deletesActive && <label className="cycle-checkbox wide">
          <input type="checkbox" required checked={confirmed} onChange={e => setConfirmed(e.currentTarget.checked)} />
          Confirm that the ledger will have no active cycle.
        </label>}
        <label className="setting-field wide">Audit reason
          <input type="text" required minLength={4} value={reason} placeholder="At least 4 characters" onInput={e => setReason(e.currentTarget.value)} />
        </label>
      </fieldset>
      {warning && <p className="control-error" role="alert">{warning}</p>}
      {stale && <p className="control-error" role="alert">The ledger changed. Close this dialog and reopen the action.</p>}
      {error && <p className="control-error" role="alert">{error}</p>}
      <div className="cycle-dialog-actions">
        <button className="btn" type="button" disabled={busy} onClick={close}>Cancel</button>
        <button className="btn primary" type="submit"
          disabled={readOnly.value || busy || stale || invalidFields || auditReasonLength(reason) < 4 || (deletesActive && !confirmed)}>
          {busy ? 'Saving…' : titles[action]}
        </button>
      </div>
    </form>
  </dialog>;
}

function RecordedUsage({ cycle }: { cycle: CudyCycle }) {
  if (cycle.closed_source === 'pending_recompute') return <StatusChip tone="warn">Pending recompute</StatusChip>;
  if (cycle.closed_used_bytes === undefined) return <span>{cycle.end_ts === null ? 'Open cycle' : 'No observations'}</span>;
  return <>
    {gib(cycle.closed_used_bytes)} total
    {cycle.night_window.enabled && cycle.closed_night_bytes !== undefined && cycle.closed_billable_bytes !== undefined &&
      <small title="Estimates are split by time between successive WAN counter samples.">
        {gib(cycle.closed_billable_bytes)} outside window · {gib(cycle.closed_night_bytes)} night
        {cycle.night_window.mode === 'separate_pool' && cycle.night_window.night_allowance_bytes !== undefined &&
          ` of ${gib(cycle.night_window.night_allowance_bytes)}`}
      </small>}
    {cycle.closed_source && <small>Telemetry · {cycle.closed_source}</small>}
  </>;
}

export function CudyCyclesPage() {
  const ledger = cudyCycles.value;
  const disabled = readOnly.value;
  const [editor, setEditor] = useState<{ selection: Selection; ledger: CudyCycleLedger } | null>(null);
  const [feedback, setFeedback] = useState('');
  useEffect(() => { void refreshCudyCycles(); }, []);
  function open(selection: Selection) {
    if (!ledger) return;
    setFeedback('');
    setEditor({ selection, ledger });
  }
  const active = ledger?.active_cycle;

  return <div className="cycle-page">
    {cudyCyclesError.value && <p className="control-error" role="alert">Could not load billing cycles. {cudyCyclesError.value}</p>}
    {!ledger && !cudyCyclesError.value && <EmptyState text="Loading billing cycles…" />}
    {ledger && <>
      <section className="panel">
        <div className="panel-header">
          <div><h2 className="panel-title">Active cycle</h2></div>
          {active && <div className="cycle-actions">
            <button type="button" className="btn" disabled={disabled} onClick={() => open({ action: 'edit', cycle: active })}>Edit Cycle</button>
            <button type="button" className="btn primary" disabled={disabled} onClick={() => open({ action: 'renew', cycle: active })}>Renew Plan</button>
          </div>}
        </div>
        <div className="panel-body">
          {active ? <>
            <h3 className="cycle-label">{active.label}</h3>
            <dl className="cycle-active">
              <div><dt>Start · {zone}</dt><dd>{timestamp(active.start_ts)}</dd></div>
              <div><dt>Allowance</dt><dd>{amount.format(active.allowance_bytes / unitBytes.GB)} GB · {gib(active.allowance_bytes)}</dd></div>
              <div><dt>Night / Free Window</dt><dd><WindowBadge window={active.night_window} /></dd></div>
            </dl>
            {active.notes && <p className="cycle-notes">{active.notes}</p>}
          </> : <EmptyState text="There is no active cycle. Use Add Cycle to start one." />}
        </div>
      </section>
      <section className="panel">
        <div className="panel-header">
          <div><h2 className="panel-title">All cycles</h2><p className="panel-caption">Timestamps shown in {zone}</p></div>
          <button type="button" className="btn primary" disabled={disabled} onClick={() => open({ action: 'add' })}>Add Cycle</button>
        </div>
        {ledger.cycles.length === 0 ? <EmptyState text="No cycles recorded." /> : <div className="cycle-history">
          <table>
            <thead><tr>{['Cycle', 'Start', 'End', 'Allowance', 'Recorded usage', 'Coverage', 'Night / Free Window', 'Actions'].map(column =>
              <th key={column} scope="col">{column}</th>)}</tr></thead>
            <tbody>
              {ledger.cycles.map(cycle => <tr key={cycle.id}>
                <th scope="row">{cycle.label}{cycle.notes && <small className="cycle-notes">{cycle.notes}</small>}</th>
                <td>{timestamp(cycle.start_ts)}</td>
                <td>{cycle.end_ts === null ? 'Active' : timestamp(cycle.end_ts)}</td>
                <td>{amount.format(cycle.allowance_bytes / unitBytes[cycle.allowance_unit])} {cycle.allowance_unit}</td>
                <td><RecordedUsage cycle={cycle} /></td>
                <td>{cycle.closed_coverage_pct === undefined ? '—' : `${amount.format(cycle.closed_coverage_pct)}%`}</td>
                <td><WindowBadge window={cycle.night_window} /></td>
                <td><div className="cycle-actions">
                  <button type="button" className="btn btn-sm" disabled={disabled} aria-label={`Edit ${cycle.label}`} onClick={() => open({ action: 'edit', cycle })}>Edit</button>
                  {cycle.end_ts !== null && <button type="button" className="btn btn-sm" disabled={disabled} aria-label={`Recompute ${cycle.label}`} onClick={() => open({ action: 'recompute', cycle })}>Recompute</button>}
                  <button type="button" className="btn btn-sm" disabled={disabled} aria-label={`Delete ${cycle.label}`} onClick={() => open({ action: 'delete', cycle })}>Delete</button>
                </div></td>
              </tr>)}
            </tbody>
          </table>
        </div>}
      </section>
    </>}
    {feedback && <p className="control-ok" role="status">{feedback}</p>}
    {editor && <CycleDialog selection={editor.selection} ledger={editor.ledger} close={() => setEditor(null)}
      saved={(data, message) => { acceptCudyCycles(data); setEditor(null); setFeedback(message); void refreshAudit(); }} />}
  </div>;
}
