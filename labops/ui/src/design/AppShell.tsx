import { Recovery } from './Recovery';
import { useState, useEffect } from 'preact/hooks';
import { catalog, notice, paths, reload, useResource } from '../api';
import type { Catalog } from '../types';
import { Button, PageHeader, Pill, TabBar } from './Primitives';
import { Pulse, Compute } from '../workspaces/Compute';
import { Network } from '../workspaces/Network';
import { Backups, Cassetto } from '../workspaces/Storage';
import { Jobs, Audit } from '../workspaces/Ledgers';
import { Connectors } from '../workspaces/Connectors';
import { Runtimes } from '../workspaces/Runtimes';
import { AITasks } from '../workspaces/Tasks';
import { Watchdog } from '../workspaces/Watchdog';
import type { ComponentType } from 'preact';

type Workspace = [
  string,
  string,
  string,
  ComponentType<{ tab: string; sub: string }>,
  Record<string, string>,
];
const pages: Record<string, Workspace> = {
  overview: ['Pulse', 'Cluster at a glance', 'M2 12h5l3-8 4 16 3-8h5', Pulse, {}],
  compute: [
    'Compute',
    'Kubernetes inventory and resource utilization',
    'M3 4h18v6H3zM3 14h18v6H3zM6 7h1M6 17h1',
    Compute,
    { nodes: 'Nodes', workloads: 'Workloads', routes: 'Routes', schedules: 'Schedules' },
  ],
  network: [
    'Network',
    'Cellular uplink and LAN trust',
    'M9 2h6v6H9zM12 8v5M5 16v-3h14v3M2 16h6v6H2zM16 16h6v6h-6z',
    Network,
    { wan: 'WAN', cycles: 'Cycles', devices: 'Devices' },
  ],
  backups: [
    'Backups',
    'Restic repository and recovery points',
    'M3 4h18v5H3zM5 9v11h14V9M10 13h4',
    Backups,
    { operations: 'Operations', targets: 'Targets', snapshots: 'Snapshots' },
  ],
  cassetto: [
    'Cassetto',
    'Cloud integrity and local cache',
    'M6 19a5 5 0 0 1-1-10 7 7 0 0 1 14 1 4.5 4.5 0 0 1-1 9z',
    Cassetto,
    { status: 'Status', policy: 'Policy' },
  ],
  connectors: [
    'Connectors',
    'External services and credentials',
    'M9 15l6-6M8 10l-4 4a4 4 0 0 0 6 6l4-4M10 8l4-4a4 4 0 0 1 6 6l-4 4',
    Connectors,
    { messaging: 'Messaging', storage: 'Storage', providers: 'Providers' },
  ],
  runtimes: [
    'Runtimes',
    'Live configuration and routing',
    'M3 7h6m4 0h8M3 17h9m4 0h5M9 4h4v6H9zM12 14h4v6h-4z',
    Runtimes,
    { 'signal-bot': 'Signal Bot', 'ai-gateway': 'AI Gateway', dataops: 'DataOps' },
  ],
  jobs: [
    'Jobs',
    'Background operations and run history',
    'M3 6l2 2 4-4M12 6h9M3 14l2 2 4-4M12 14h9M12 20h9',
    Jobs,
    { active: 'Active', history: 'History' },
  ],
  tasks: [
    'AI Tasks',
    'Scheduled, event-driven and manual AI tasks',
    'M5 5h14v14H5zM8 9h8M8 13h8M8 16h4',
    AITasks,
    {},
  ],
  watchdog: [
    'Watchdog',
    'Alarm response and Signal delivery',
    'M12 2l8 3v6q0 7-8 11-8-4-8-11V5zM9 11l2 2 4-4',
    Watchdog,
    { alarms: 'Alarms', rules: 'Rules', delivery: 'Delivery' },
  ],
  audit: [
    'Audit Log',
    'Operator changes · Africa/Tripoli',
    'M5 3h14v18H5zM9 8h6M9 12h6M9 16h4',
    Audit,
    {},
  ],
};
function Icon({ path }: { path: string }) {
  return (
    <svg
      aria-hidden="true"
      width="19"
      height="19"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="1.8"
      stroke-linecap="round"
      stroke-linejoin="round"
    >
      <path d={path} />
    </svg>
  );
}
export function AppShell() {
  const [hash, set] = useState(location.hash),
    [compact, collapse] = useState(false),
    [mobile, open] = useState(false);
  const [theme, select] = useState(document.documentElement.dataset.theme || 'system');
  const session = useResource<Catalog>(paths.control, 60000);
  useEffect(() => {
    catalog.value = session.error ? undefined : session.data;
  }, [session.data, session.error]);
  useEffect(() => {
    function route() {
      set(location.hash);
      open(false);
      window.scrollTo(0, 0);
    }
    function escape(e: KeyboardEvent) {
      if (e.key === 'Escape') open(false);
    }
    addEventListener('hashchange', route);
    addEventListener('keydown', escape);
    return () => {
      removeEventListener('hashchange', route);
      removeEventListener('keydown', escape);
    };
  }, []);
  const [, module, section, sub] = hash.split('/');
  const oldGateway = module === 'runtimes' && section === 'ai-gateway';
  const route = oldGateway && sub === 'tasks' ? 'tasks' : oldGateway && sub === 'history' ? 'jobs' : module;
  const activeSection = oldGateway && route === 'jobs' ? 'history' : section;
  const id = Object.hasOwn(pages, route) ? route : 'overview';
  const [title, subtitle, , Page, tabs] = pages[id],
    tab = Object.hasOwn(tabs, activeSection) ? activeSection : Object.keys(tabs)[0] || '';
  return (
    <div class={'shell ' + (compact ? 'compact ' : '') + (mobile ? 'opened' : '')}>
      {mobile && <Button class="veil" aria-label="Close navigation" onClick={() => open(false)} />}
      <aside>
        <div class="brand">
          <i>
            <Icon path={pages.overview[2]} />
          </i>
          <b>LabOps</b>
          <small>v2</small>
        </div>
        {Object.entries(pages).map(([key, [name, , path]], i) => (
          <FragmentGroup
            key={key}
            group={
              (
                { 0: 'Infrastructure', 3: 'Data protection', 5: 'Services', 7: 'Operations' } as Record<
                  number,
                  string
                >
              )[i]
            }
          >
            <a
              title={name}
              aria-label={name}
              aria-current={id === key ? 'page' : undefined}
              href={'#/' + key}
              onClick={() => open(false)}
            >
              <Icon path={path} />
              <span>{name}</span>
            </a>
          </FragmentGroup>
        ))}
        <Button class="collapse" onClick={() => collapse(!compact)} aria-label="Toggle sidebar">
          {compact ? '»' : '«  Collapse sidebar'}
        </Button>
      </aside>
      <div class="workspace">
        <div class="top row">
          <Button class="menu" aria-label="Open navigation" onClick={() => open(true)}>
            ☰
          </Button>
          <Pill tone={session.error ? 'bad' : session.data ? 'good' : ''}>
            ● {session.error ? 'Offline' : session.data ? 'Connected' : 'Connecting'}
          </Pill>
          <select
            aria-label="Theme"
            value={theme}
            onChange={(e) => {
              const v = e.currentTarget.value;
              select(v);
              document.documentElement.dataset.theme = v;
              try {
                localStorage.setItem('labops.theme', v);
              } catch {}
            }}
          >
            <option value="system">System</option>
            <option value="alabaster">Alabaster</option>
            <option value="graphite">Graphite</option>
          </select>
          <Button id="refreshButton" aria-label="Refresh" title="Refresh" onClick={reload}>
            <Icon path="M21 4v6h-6M3 20v-6h6M20 10a8 8 0 0 0-15-2M4 14a8 8 0 0 0 15 2" />
          </Button>
          <div class="operator" title={session.data?.actor}>
            <i>{session.data?.actor.slice(0, 2).toUpperCase() || '–'}</i>
            <div>
              {session.data?.actor}
              <small>{catalog.value?.mutations ? 'Operator mode' : 'Read-only mode'}</small>
            </div>
          </div>
        </div>
        <main class={id === 'overview' ? 'stack pulse' : 'stack'}>
          <PageHeader title={title} subtitle={subtitle} />
          {tab && <TabBar base={id} tabs={tabs} active={tab} />}
          {session.error && <div role="alert">{session.error}</div>}
          <Page key={id + tab} tab={tab} sub={sub} />
        </main>
      </div>
      <Recovery />{' '}
      {notice.value && (
        <div class="toast" role="status">
          {notice.value}
        </div>
      )}
    </div>
  );
}
function FragmentGroup({ group, children }: { group?: string; children: preact.ComponentChildren }) {
  return (
    <>
      {group && <small>{group}</small>}
      {children}
    </>
  );
}
