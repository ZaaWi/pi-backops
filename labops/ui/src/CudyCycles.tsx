import { useEffect } from 'preact/hooks';
import { EmptyState, StatusChip } from './Shared';
import { cudyCycles, cudyCyclesError, refreshCudyCycles } from './store';
import type { CudyCycle, NightWindow } from './types';

const zone = 'Africa/Tripoli';
const unitBytes = { GB: 1e9, GiB: 2 ** 30 };
const displayClock = new Intl.DateTimeFormat('en-GB', {
  timeZone: zone, dateStyle: 'medium', timeStyle: 'medium',
});
const amount = new Intl.NumberFormat('en', { maximumFractionDigits: 3 });

const timestamp = (ts: number) => displayClock.format(new Date(ts * 1000));
const gib = (bytes: number) => `${amount.format(bytes / unitBytes.GiB)} GiB`;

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

function RecordedUsage({ cycle }: { cycle: CudyCycle }) {
  const total = cycle.total_wan_bytes ?? cycle.closed_used_bytes;
  const billable = cycle.billable_bytes ?? cycle.closed_billable_bytes;
  const night = cycle.night_bytes ?? cycle.closed_night_bytes;
  const source = cycle.usage_source ?? cycle.closed_source;
  const used = total ?? cycle.used_bytes;
  if (used == null) return <span>No observations</span>;
  return <>
    {total == null ? `${gib(used)} billable` : `${gib(used)} total`}
    {cycle.night_window.enabled && night != null && billable != null &&
      <small>{gib(billable)} billable · {gib(night)} night</small>}
    {source && <small>Telemetry · {source}</small>}
  </>;
}

export function CudyCyclesPage() {
  const ledger = cudyCycles.value;
  useEffect(() => { void refreshCudyCycles(); }, []);
  const active = ledger?.active_cycle;

  return <div className="cycle-page">
    {cudyCyclesError.value && <p className="control-error" role="alert">Could not load billing cycles. {cudyCyclesError.value}</p>}
    {!ledger && !cudyCyclesError.value && <EmptyState text="Loading billing cycles…" />}
    {ledger && <>
      <section className="panel">
        <div className="panel-header">
          <div><h2 className="panel-title">Active cycle</h2></div>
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
          </> : <EmptyState text="No active cycle. Manage billing cycles in the pi-mix dashboard." />}
        </div>
      </section>
      <section className="panel">
        <div className="panel-header">
          <div><h2 className="panel-title">All cycles</h2><p className="panel-caption">Manage cycles in pi-mix. Timestamps shown in {zone}.</p></div>
        </div>
        {ledger.cycles.length === 0 ? <EmptyState text="No cycles recorded." /> : <div className="cycle-history">
          <table>
            <thead><tr>{['Cycle', 'Start', 'End', 'Allowance', 'Recorded usage', 'Coverage', 'Night / Free Window'].map(column =>
              <th key={column} scope="col">{column}</th>)}</tr></thead>
            <tbody>
              {ledger.cycles.map(cycle => <tr key={cycle.id}>
                <th scope="row">{cycle.label}{cycle.notes && <small className="cycle-notes">{cycle.notes}</small>}</th>
                <td>{timestamp(cycle.start_ts)}</td>
                <td>{cycle.end_ts === null ? 'Active' : timestamp(cycle.end_ts)}</td>
                <td>{gib(cycle.allowance_bytes)}</td>
                <td><RecordedUsage cycle={cycle} /></td>
                <td>{(cycle.coverage_pct ?? cycle.closed_coverage_pct) == null ? '—' : `${amount.format((cycle.coverage_pct ?? cycle.closed_coverage_pct)!)}%`}</td>
                <td><WindowBadge window={cycle.night_window} /></td>
              </tr>)}
            </tbody>
          </table>
        </div>}
      </section>
    </>}
  </div>;
}
