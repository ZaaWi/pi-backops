import { signal } from '@preact/signals';

export const CUDY_CYCLES_SCOPE = 'cudy-cycles';
export const CUDY_CYCLES_TITLE = 'Plan & Billing Cycles';

export type PageName = 'overview' | 'workloads' | 'services' | 'automation' | 'configuration' | 'signal' | 'control' | 'audit' | 'watchdog' | 'backups' | 'cassetto';

export interface RouteState {
  page: PageName;
  scope?: string;
}

const PAGES: PageName[] = ['overview', 'workloads', 'services', 'automation', 'configuration', 'signal', 'control', 'audit', 'watchdog', 'backups', 'cassetto'];

function splitHash(hash: string): string[] {
  return hash.replace(/^#\/?/, '').split('/').filter(Boolean);
}

function parseRoute(): RouteState {
  const [first, second] = splitHash(window.location.hash);
  if (!first) return { page: 'overview' };
  const page = (PAGES as string[]).includes(first) ? (first as PageName) : 'overview';
  if (page === 'control' && second) {
    try { return { page, scope: decodeURIComponent(second) }; } catch { return { page }; }
  }
  return { page };
}

export const route = signal<RouteState>(parseRoute());

export function href(page: PageName, scope?: string): string {
  return scope ? `#/control/${encodeURIComponent(scope)}` : `#/${page}`;
}

export function isActive(page: PageName, scope?: string): boolean {
  const r = route.value;
  if (scope !== undefined) return r.page === 'control' && r.scope === scope;
  if (page === 'control') return r.page === 'control' && r.scope === undefined;
  return r.page === page;
}

if (typeof window !== 'undefined') {
  window.addEventListener('hashchange', () => {
    route.value = parseRoute();
  });
}
