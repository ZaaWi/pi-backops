import { useState } from 'preact/hooks';
import { api, auditReasonLength } from './api';
import { href } from './router';
import { computed } from '@preact/signals';
import { alerts, alertsError, refreshAlerts, submitScope, lastRefreshedAt, overview, overviewError, searchTerm } from './store';
import type {
  AutomationSummary,
  NodeSummary,
  RuntimeSummary,
  ServiceSummary,
  WarningSummary,
  WorkloadSummary,
} from './types';
import { Chip, Code, DataTable, EmptyState, PrimaryCell, Truncated, type StatusTone, type TableColumn } from './Shared';

function workloadStatus(w: WorkloadSummary): StatusTone {
  if (w.desired === 0) return { key: 'stopped', label: 'Stopped', tone: 'neutral' };
  if (w.ready === w.desired && w.available === w.desired && w.updated === w.desired) {
    return { key: 'healthy', label: 'Healthy', tone: 'ok' };
  }
  return { key: 'review', label: 'Needs review', tone: 'warn' };
}

export const heroCopy = computed(() => {
  const o = overview.value;
  return o && o.readOnly
    ? 'A calm, read-only view of the services, workloads, and automations running in your lab.'
    : 'A calm view of the services, workloads, and automations running in your lab, with audited runtime controls below.';
});

function matches(text: string): boolean {
  const term = searchTerm.value.trim().toLowerCase();
  return !term || text.toLowerCase().includes(term);
}

function filtering(): boolean {
  return searchTerm.value.trim().length > 0;
}

function PanelHeader({ title, caption, count, total, noun }: {
  title: string;
  caption: string;
  count: number;
  total: number;
  noun: string;
}) {
  return (
    <div className="panel-header">
      <div>
        <h2 className="panel-title">{title}</h2>
        <p className="panel-caption">{caption}</p>
      </div>
      <span className="section-count">
        {filtering() ? `${count} of ${total}` : `${total} ${noun}${total === 1 ? '' : 's'}`}
      </span>
    </div>
  );
}

export function HeroSide() {
  const o = overview.value;
  return (
    <div className="hero-side">
      <div className="search-wrap">
        <span aria-hidden="true">⌕</span>
        <label className="sr-only" htmlFor="searchInput">Filter inventory</label>
        <input
          id="searchInput"
          className="search"
          type="search"
          placeholder="Filter by name, namespace, image…"
          autocomplete="off"
          value={searchTerm.value}
          onInput={e => { searchTerm.value = (e.target as HTMLInputElement).value; }}
        />
      </div>
      <div className="sync-summary">
        <strong>
          {o
            ? `Updated ${new Date(o.generatedAt).toLocaleString()}`
            : lastRefreshedAt.value
              ? `Last update ${lastRefreshedAt.value.toLocaleTimeString()}`
              : 'Loading inventory…'}
        </strong>
        <span>{o && o.warnings.length ? 'Partial inventory — some API reads failed' : 'Kubernetes API read successful'}</span>
      </div>
    </div>
  );
}

function StatsGrid() {
  const o = overview.value;
  if (!o) return null;
  const ready = o.nodes.filter(n => n.ready).length;
  const healthy = o.workloads.filter(w => workloadStatus(w).key === 'healthy').length;
  const stopped = o.workloads.filter(w => w.desired === 0).length;
  const suspended = o.automations.filter(a => a.suspended).length;
  return (
    <section className="stats" aria-label="Cluster summary">
      <article className="stat-card">
        <div className="stat-label">Nodes <span className="stat-icon" aria-hidden="true">◇</span></div>
        <div className="stat-value">{o.nodes.length}</div>
        <div className="stat-note">{ready} ready · {o.nodes.length - ready} not ready</div>
      </article>
      <article className="stat-card">
        <div className="stat-label">Workloads <span className="stat-icon" aria-hidden="true">▦</span></div>
        <div className="stat-value">{o.workloads.length}</div>
        <div className="stat-note">{healthy} healthy · {stopped} stopped · {o.workloads.length - healthy - stopped} need review</div>
      </article>
      <article className="stat-card">
        <div className="stat-label">Services <span className="stat-icon" aria-hidden="true">◈</span></div>
        <div className="stat-value">{o.services.length}</div>
        <div className="stat-note">Across reviewed namespaces</div>
      </article>
      <article className="stat-card">
        <div className="stat-label">Automations <span className="stat-icon" aria-hidden="true">◷</span></div>
        <div className="stat-value">{o.automations.length}</div>
        <div className="stat-note">{suspended} suspended</div>
      </article>
      <article className={`stat-card ${o.warnings.length ? 'alert' : ''}`}>
        <div className="stat-label">Attention <span className="stat-icon" aria-hidden="true">!</span></div>
        <div className="stat-value">{o.warnings.length}</div>
        <div className="stat-note">{o.warnings.length ? 'Review before making changes' : 'No warnings reported'}</div>
      </article>
    </section>
  );
}

function NodesPanel({ nodes }: { nodes: NodeSummary[] }) {
  const rows = nodes.filter(n => matches([n.name, n.version, n.arch, n.os, n.ready ? 'ready' : 'not ready'].join(' ')));
  const columns: TableColumn<NodeSummary>[] = [
    { label: 'Node', render: n => <PrimaryCell name={n.name} detail={`${n.os} · ${n.arch}`} /> },
    { label: 'Status', render: n => <Chip status={n.ready ? { key: 'ready', label: 'Ready', tone: 'ok' } : { key: 'down', label: 'Not ready', tone: 'bad' }} /> },
    { label: 'Kubernetes', render: n => n.version || '—' },
  ];
  return (
    <section className="panel" id="nodes">
      <PanelHeader title="Cluster nodes" caption="Control-plane and worker readiness" count={rows.length} total={nodes.length} noun="node" />
      <div className="panel-body">
        <DataTable columns={columns} rows={rows} emptyLabel={filtering() ? 'No nodes match this filter.' : 'No nodes returned from the Kubernetes API.'} />
      </div>
    </section>
  );
}

function WarningsPanel({ warnings }: { warnings: WarningSummary[] }) {
  const rows = warnings.filter(w => matches(`${w.namespace} ${w.message}`));
  return (
    <section className="panel" id="warnings">
      <div className="panel-header">
        <div>
          <h2 className="panel-title">Needs attention</h2>
          <p className="panel-caption">Safe read/API warnings from the last sync</p>
        </div>
      </div>
      {rows.length ? (
        <div className="warning-list">
          {rows.map((w, i) => (
            <div className="warning" key={`${w.namespace}-${i}`}>
              <span className="warning-icon" aria-hidden="true">!</span>
              <div>
                <strong>{w.namespace}</strong>
                <span>{w.message}</span>
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div className="panel-body">
          <EmptyState
            text={filtering() ? 'No warnings match this filter.' : 'No read or API warnings. The last sync looks clean.'}
            icon="✓"
          />
        </div>
      )}
    </section>
  );
}

function WorkloadsPanel({ workloads }: { workloads: WorkloadSummary[] }) {
  const rows = workloads.filter(w => matches([w.namespace, w.name, ...(w.images || [])].join(' ')));
  const columns: TableColumn<WorkloadSummary>[] = [
    { label: 'Workload', render: w => <PrimaryCell name={w.name} detail={`${w.namespace} · ${w.kind ?? 'deployments'}`} /> },
    { label: 'Ready', render: w => `${w.ready} / ${w.desired}` },
    { label: 'State', render: w => <Chip status={workloadStatus(w)} /> },
    { label: 'Container image', render: w => <Truncated value={(w.images || []).join(', ') || 'No image reported'} /> },
  ];
  return (
    <section className="panel" id="workloads">
      <PanelHeader title="Workloads" caption="Deployment and StatefulSet readiness across the reviewed namespaces" count={rows.length} total={workloads.length} noun="workload" />
      <div className="panel-body">
        <DataTable columns={columns} rows={rows} emptyLabel={filtering() ? 'No workloads match this filter.' : 'No workloads found.'} />
      </div>
    </section>
  );
}

function ServicesPanel({ services }: { services: ServiceSummary[] }) {
  const rows = services.filter(s => matches([s.namespace, s.name, s.type, s.clusterIP, ...(s.ports || [])].map(String).join(' ')));
  const columns: TableColumn<ServiceSummary>[] = [
    { label: 'Service', render: s => <PrimaryCell name={s.name} detail={s.namespace} /> },
    { label: 'Type', render: s => <Chip status={s.type === 'ClusterIP' ? { key: 'c', label: s.type, tone: 'neutral' } : { key: 'e', label: s.type, tone: 'warn' }} /> },
    { label: 'Cluster IP', render: s => s.clusterIP || 'None' },
    { label: 'Ports', render: s => (s.ports || []).join(', ') || '—' },
  ];
  return (
    <section className="panel" id="services">
      <PanelHeader title="Services" caption="Internal endpoints exposed by the lab" count={rows.length} total={services.length} noun="service" />
      <div className="panel-body">
        <DataTable columns={columns} rows={rows} emptyLabel={filtering() ? 'No services match this filter.' : 'No services found.'} />
      </div>
    </section>
  );
}

function AutomationsPanel({ automations }: { automations: AutomationSummary[] }) {
  const rows = automations.filter(a => matches([a.namespace, a.name, a.schedule, a.suspended ? 'suspended' : 'enabled'].join(' ')));
  const columns: TableColumn<AutomationSummary>[] = [
    { label: 'CronJob', render: a => <PrimaryCell name={a.name} detail={a.namespace} /> },
    { label: 'Schedule', render: a => <Code>{a.schedule}</Code> },
    { label: 'State', render: a => <Chip status={a.suspended ? { key: 's', label: 'Suspended', tone: 'warn' } : { key: 'e', label: 'Enabled', tone: 'ok' }} /> },
    { label: 'Active', render: a => a.active },
  ];
  return (
    <section className="panel" id="automation">
      <PanelHeader title="Automation" caption="Scheduled jobs and suspension state" count={rows.length} total={automations.length} noun="job" />
      <div className="panel-body">
        <DataTable columns={columns} rows={rows} emptyLabel={filtering() ? 'No automations match this filter.' : 'No CronJobs in the reviewed namespaces.'} />
      </div>
    </section>
  );
}

function RuntimePanel({ runtime }: { runtime: RuntimeSummary[] }) {
  const rows = runtime.filter(r => matches([r.namespace, r.name, ...(r.fields || [])].join(' ')));
  const columns: TableColumn<RuntimeSummary>[] = [
    { label: 'Resource', render: r => <PrimaryCell name={r.name} detail={r.namespace} /> },
    { label: 'Approved fields', render: r => <div className="runtime-fields">{(r.fields || []).map(f => <Code key={f}>{f}</Code>)}</div> },
    { label: 'Revision', render: r => r.resourceVersion || '—' },
  ];
  return (
    <section className="panel" id="configuration">
      <PanelHeader title="Runtime configuration" caption="Approved ConfigMap metadata only — values and Secrets stay private" count={rows.length} total={runtime.length} noun="approved resource" />
      <div className="panel-body">
        <DataTable columns={columns} rows={rows} emptyLabel={filtering() ? 'No configuration matches this filter.' : 'No approved runtime ConfigMaps were readable.'} />
      </div>
    </section>
  );
}

function InventoryPlaceholder() {
  return (
    <section className="panel">
      <div className="panel-body">
        <EmptyState text="The inventory could not be loaded yet." />
      </div>
    </section>
  );
}

function WatchdogPanel() {
  const data = alerts.value;
  const error = alertsError.value;
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState('');
  const muted = !!data && data.config.muted_until > Date.now() / 1000;
  const activeKeys = new Set(data?.checks.filter(c => c.status === 'firing').map(c => c.key));
  const activeAlerts = (data?.alerts ?? []).filter(a => activeKeys.has(a.rule_id || a.key)).slice(-20).reverse();
  const changeMute = async () => {
    setBusy(true); setResult('');
    try {
      const current = await api.scope('watchdog');
      await submitScope('watchdog', { reason: reason.trim(), doc: { ...current.doc, muted_until: muted ? 0 : Math.floor(Date.now() / 1000) + 3600 } });
      setReason(''); await refreshAlerts();
    } catch (error) { setResult(error instanceof Error ? error.message : String(error)); }
    finally { setBusy(false); }
  };
  return <section className="panel" id="watchdog">
    <div className="panel-header"><div><h2 className="panel-title">Watchdog</h2><p className="panel-caption">Router, sensor ingestion, and cluster health · checks every 30 seconds</p></div><a href={href('watchdog')}>Configure Watchdog</a></div>
    <div className="panel-body">
      {error && <p className="control-error">Watchdog update failed: {error}</p>}
      {!data ? <EmptyState text="Loading Watchdog checks…" /> : <>
        <p>{data.config.enabled ? 'Enabled' : 'Disabled'} · {muted ? `Muted until ${new Date(data.config.muted_until * 1000).toLocaleString()}` : 'Alerts unmuted'}</p>
        <div className="control-actions">
          <label className="setting-field">Change reason<input value={reason} placeholder="Reason for mute change" disabled={data.readOnly || busy} onInput={e => setReason((e.target as HTMLInputElement).value)} /></label>
          <button className="btn" type="button" disabled={data.readOnly || busy || auditReasonLength(reason) < 4} onClick={() => void changeMute()}>{muted ? 'Unmute' : 'Mute for 60 minutes'}</button>
        </div>
        {result && <p className="control-error">{result}</p>}
        <DataTable columns={[
          { label: 'Check', render: c => <PrimaryCell name={c.key} detail={c.domain} /> },
          { label: 'Status', render: c => <Chip status={{ key: c.status, label: c.status === 'firing' ? c.severity : c.status, tone: c.status === 'firing' ? 'bad' : c.status === 'healthy' ? 'ok' : c.status === 'disabled' ? 'neutral' : 'warn' }} /> },
          { label: 'Details', render: c => c.message },
        ]} rows={data.checks} emptyLabel="Waiting for the first Watchdog evaluation." />
        <h3>Active alerts</h3>
        {activeAlerts.length ? activeAlerts.map(a => <p key={a.id}><strong>{a.severity}</strong> · {new Date(a.timestamp * 1000).toLocaleString()} · {a.message}</p>) : <EmptyState text="No active alerts." />}
      </>}
    </div>
  </section>;
}

export function OverviewPage() {
  const o = overview.value;
  const err = overviewError.value;
  if (err && !o) {
    return (
      <section className="panel">
        <div className="panel-body">
          <EmptyState text={`Inventory unavailable: ${err}`} icon="⚠" />
        </div>
      </section>
    );
  }
  if (!o) return <InventoryPlaceholder />;
  return (
    <>
      <StatsGrid />
      <WatchdogPanel />
      <div className="overview-grid">
        <NodesPanel nodes={o.nodes} />
        <WarningsPanel warnings={o.warnings} />
      </div>
    </>
  );
}

export function WorkloadsPage() {
  const o = overview.value;
  const err = overviewError.value;
  if (err && !o) return <EmptyState text={`Workloads unavailable: ${err}`} icon="⚠" />;
  if (!o) return <InventoryPlaceholder />;
  return <WorkloadsPanel workloads={o.workloads} />;
}

export function ServicesPage() {
  const o = overview.value;
  const err = overviewError.value;
  if (err && !o) return <EmptyState text={`Services unavailable: ${err}`} icon="⚠" />;
  if (!o) return <InventoryPlaceholder />;
  return <ServicesPanel services={o.services} />;
}

export function AutomationPage() {
  const o = overview.value;
  const err = overviewError.value;
  if (err && !o) return <EmptyState text={`Automations unavailable: ${err}`} icon="⚠" />;
  if (!o) return <InventoryPlaceholder />;
  return <AutomationsPanel automations={o.automations} />;
}

export function ConfigurationPage() {
  const o = overview.value;
  const err = overviewError.value;
  if (err && !o) return <EmptyState text={`Configuration unavailable: ${err}`} icon="⚠" />;
  if (!o) return <InventoryPlaceholder />;
  return <RuntimePanel runtime={o.runtime} />;
}
