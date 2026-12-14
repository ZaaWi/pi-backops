import { Jobs } from './Jobs';
import { Cassetto } from './Cassetto';
import { Backups } from './Backups';
import { refreshBackups } from './store';
import { Fragment } from 'preact';
import { useEffect } from 'preact/hooks';
import { computed } from '@preact/signals';
import { catalog, overview, overviewError, overviewLoading, refreshAll, refreshAlerts, watchdogState, refreshCudyCycles, cudyCyclesLoading } from './store';
import { CUDY_CYCLES_SCOPE, CUDY_CYCLES_TITLE, href, isActive, route } from './router';
import type { PageName } from './router';
import { OverviewPage, WorkloadsPage, ServicesPage, AutomationPage, ConfigurationPage, HeroSide } from './Overview';
import { ControlPage, ControlScopePage, AuditPage, SignalPage } from './Control';
import { CudyCyclesPage } from './CudyCycles';
import { WatchdogPage } from './Watchdog';

const connectionState = computed(() => {
  if (overviewLoading.value && overview.value) return 'Syncing';
  if (overview.value) return 'Connected';
  return overviewError.value ? 'Unavailable' : 'Connecting';
});

const isReadOnly = computed(() => !!(catalog.value && catalog.value.readOnly));

function SafetyCard() {
  const readOnly = isReadOnly.value;
  return (
    <div className="safety-card">
      <div className="safety-heading">
        <span className="live-dot" aria-hidden="true"></span>
        <span>{readOnly ? 'Read-only mode' : 'Operator mode'}</span>
      </div>
      <p>
        {readOnly
          ? 'Inventory and health visibility only. No cluster mutations are exposed here.'
          : 'Changes are audited (§7) and gateway secrets are masked reads only. A change reason is always required.'}
      </p>
    </div>
  );
}

function ConnectionBadge() {
  return (
    <div id="connection" className={`connection ${overviewLoading.value ? 'is-stale' : ''}`}>
      <span className="connection-dot" aria-hidden="true"></span>
      <span>{connectionState.value}</span>
    </div>
  );
}

function RefreshButton() {
  return (
    <button
      id="refreshButton"
      className="refresh-button"
      type="button"
      aria-busy={overviewLoading.value || cudyCyclesLoading.value}
      onClick={() => {
        refreshAll();
        if (isActive('backups')) void refreshBackups();
        if (isActive('cassetto')) window.dispatchEvent(new Event('refresh-cassetto'));
        if (isActive('control', CUDY_CYCLES_SCOPE)) void refreshCudyCycles();
      }}
    >
      <span className="refresh-icon" aria-hidden="true">↻</span>Refresh
    </button>
  );
}

const PAGE_META: Record<PageName, { label: string; breadcrumb: string; caption: string }> = {
  overview: { label: 'Overview', breadcrumb: 'Overview', caption: 'Cluster inventory, node readiness, and health warnings from the last read sync.' },
  workloads: { label: 'Workloads', breadcrumb: 'Workloads', caption: 'Deployment readiness across the reviewed namespaces.' },
  services: { label: 'Services', breadcrumb: 'Services', caption: 'Internal endpoints exposed by the lab.' },
  automation: { label: 'Automation', breadcrumb: 'Automation', caption: 'Scheduled jobs and suspension state.' },
  configuration: { label: 'Configuration', breadcrumb: 'Configuration', caption: 'Approved runtime configuration metadata — values stay private.' },
  signal: { label: 'Signal Bot', breadcrumb: 'Signal Bot', caption: 'Live assistant behavior, routing, privacy, and access settings — no YAML edits or bot restart.' },
  jobs: { label: 'Jobs', breadcrumb: 'Jobs', caption: 'Monitor active operations and execution history across Backups and Cassetto.' },
  backups: { label: 'Backups', breadcrumb: 'Backups', caption: 'Run and verify backups, browse recovery points and manage upload policy.' },
  cassetto: { label: 'Cassetto', breadcrumb: 'Cassetto', caption: 'Manage cloud storage, overnight sync and local copies for the family phone vault.' },
  watchdog: { label: 'Watchdog', breadcrumb: 'Watchdog', caption: 'Live checks and audited alarm policies for the router, sensors, and cluster.' },
  control: { label: 'Control', breadcrumb: 'Control', caption: 'Watchdog settings and governed gateway changes, with a reason recorded for each change.' },
  audit: { label: 'Audit', breadcrumb: 'Audit', caption: 'Append-only change history.' },
};

function Breadcrumb() {
  const r = route.value;
  return (
    <nav className="breadcrumb" aria-label="Breadcrumb">
      <span className="crumb">LabOps</span>
      <span className="crumb-sep" aria-hidden="true">/</span>
      <strong className="crumb-current">{PAGE_META[r.page].breadcrumb}</strong>
      {r.page === 'control' && r.scope && (
        <>
          <span className="crumb-sep" aria-hidden="true">/</span>
          <span className="crumb-current">{r.scope === CUDY_CYCLES_SCOPE ? CUDY_CYCLES_TITLE : r.scope}</span>
        </>
      )}
    </nav>
  );
}

function Topbar() {
  return (
    <div className="topbar">
      <Breadcrumb />
      <div className="top-actions">
        <ConnectionBadge />
        {!isActive('jobs') && <RefreshButton />}
      </div>
    </div>
  );
}

const HERO_SIDE_PAGES: PageName[] = ['overview', 'workloads', 'services', 'automation', 'configuration'];

const NAV_SECTIONS: { label: string; items: { page: PageName; icon: string; label: string }[] }[] = [
  { label: 'Workspace', items: [
    { page: 'overview', icon: '⌂', label: 'Overview' },
    { page: 'workloads', icon: '▦', label: 'Workloads' },
    { page: 'services', icon: '◈', label: 'Services' },
    { page: 'automation', icon: '◷', label: 'Automation' },
    { page: 'configuration', icon: '⚙', label: 'Configuration' },
  ] },
  { label: 'Operations', items: [
    { page: 'backups', icon: '↥', label: 'Backups' },
    { page: 'cassetto', icon: '▣', label: 'Cassetto' },
    { page: 'jobs', icon: '◷', label: 'Jobs' },
    { page: 'watchdog', icon: '◈', label: 'Watchdog' },
    { page: 'signal', icon: '◉', label: 'Signal Bot' },
    { page: 'control', icon: '✎', label: 'Runtime controls' },
    { page: 'audit', icon: '▤', label: 'Audit log' },
  ] },
];

function ScopeSubnav() {
  const r = route.value;
  if (r.page !== 'control') return null;
  const defs = (catalog.value?.scopes ?? []).filter(def => def.section !== 'signal' && def.section !== 'watchdog');
  return (
    <nav className="scope-subnav" aria-label="Control scopes">
      <a className={`scope-link ${isActive('control', CUDY_CYCLES_SCOPE) ? 'active' : ''}`}
        aria-current={isActive('control', CUDY_CYCLES_SCOPE) ? 'page' : undefined}
        href={href('control', CUDY_CYCLES_SCOPE)}>{CUDY_CYCLES_TITLE}</a>
      {defs.map(def => (
        <a key={def.name} className={`scope-link ${isActive('control', def.name) ? 'active' : ''}`} href={href('control', def.name)}>
          {def.title}
        </a>
      ))}
    </nav>
  );
}

function Sidebar() {
  return (
    <aside className="sidebar">
      <a className="brand" href={href('overview')} aria-label="LabOps home">
        <span className="brand-mark" aria-hidden="true">L</span>
        <span className="brand-text"><span className="brand-name">LabOps</span><span className="brand-subtitle">Cluster operations</span></span>
      </a>
      <div className="sidebar-spacer"></div>
      <nav className="nav" aria-label="Primary navigation">
        {NAV_SECTIONS.map((section, i) => (
          <div className="nav-section" key={i}>
            {section.label && <div className="nav-label">{section.label}</div>}
            {section.items.map(item => (
              <Fragment key={item.page}>
                <a
                  href={href(item.page)}
                  className={isActive(item.page) ? 'active' : ''}
                  aria-current={isActive(item.page) ? 'page' : undefined}
                >
                  <span className="nav-icon" aria-hidden="true">{item.icon}</span>
                  <span>{item.label}</span>
                  {item.page === 'watchdog' && !!watchdogState.value?.checks.some(c => c.status === 'firing') && <span className="wd-nav-badge">{watchdogState.value.checks.filter(c => c.status === 'firing').length}</span>}
                </a>
                {item.page === 'control' && <ScopeSubnav />}
              </Fragment>
            ))}
          </div>
        ))}
      </nav>
      <div className="sidebar-spacer"></div>
      <div className="sidebar-footer">
        <SafetyCard />
        <p className="sidebar-hint">Read-only mode if mutations are disabled by the operator.</p>
      </div>
    </aside>
  );
}

function PageHeader() {
  const r = route.value;
  const meta = PAGE_META[r.page];
  let title = meta.label;
  let caption = meta.caption;
  let eyebrow = 'LabOps';
  if (r.page === 'overview') {
    title = 'Cluster at a glance';
    eyebrow = 'Operations overview';
  }
  if (r.page === 'control' && r.scope) {
    const def = catalog.value?.scopes.find(s => s.name === r.scope);
    if (r.scope === CUDY_CYCLES_SCOPE) {
      title = CUDY_CYCLES_TITLE;
      caption = 'View Cudy allowances, renewals, and Night / Free Windows in this read-only ledger.';
    } else if (def) { title = def.title; caption = def.help; }
  }
  return (
    <header className="hero">
      <div>
        <p className="eyebrow">{eyebrow}</p>
        <h1>{title}</h1>
        <p className="hero-copy">{caption}</p>
      </div>
      {HERO_SIDE_PAGES.includes(r.page) && <HeroSide />}
    </header>
  );
}

function Page() {
  const r = route.value;
  switch (r.page) {
    case 'workloads': return <WorkloadsPage />;
    case 'services': return <ServicesPage />;
    case 'automation': return <AutomationPage />;
    case 'configuration': return <ConfigurationPage />;
    case 'jobs': return <Jobs key={r.scope || 'all'} filter={r.scope || 'all'} caption={PAGE_META.jobs.caption} />;
    case 'backups': return <Backups />;
    case 'cassetto': return <Cassetto />;
    case 'watchdog': return <WatchdogPage />;
    case 'signal': return <SignalPage />;
    case 'control':
      if (r.scope === CUDY_CYCLES_SCOPE) return <CudyCyclesPage />;
      return r.scope ? <ControlScopePage scopeName={r.scope} /> : <ControlPage />;
    case 'audit': return <AuditPage />;
    case 'overview':
    default: return <OverviewPage />;
  }
}

export default function App() {
  useEffect(() => {
    void refreshAll();
    const timer = window.setInterval(() => void refreshAlerts(), 15000);
    return () => window.clearInterval(timer);
  }, []);

  return (
    <div className="app-shell">
      <Sidebar />
      <main className="main">
        <Topbar />
        {!isActive('jobs') && <PageHeader />}
        <div className="content-wrap">
          <Page />
          <p className="footer-note">LabOps · local operator access — changes via Control require a change reason and are always audited (§7).</p>
        </div>
      </main>
    </div>
  );
}
