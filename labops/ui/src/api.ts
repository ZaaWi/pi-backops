import { signal } from '@preact/signals';
import { useEffect, useState } from 'preact/hooks';
import type { Catalog } from './types';

export const paths = {
  overview: '/api/overview',
  control: '/api/control',
  summary: '/api/v2/status/summary',
  watch: '/api/watchdog',
  alerts: '/api/v2/watchdog/alerts',
  backup: '/api/backups/overview',
  credentials: '/api/backups/credentials/status',
  connect: '/api/backups/credentials/connect',
  oauth: '/api/backups/oauth/google/url',
  vault: '/api/v2/cassetto',
  account: '/api/v2/connectors/signal/account',
  senders: '/api/v2/runtimes/signal-bot/senders',
  dataops: '/api/v2/runtimes/dataops',
  ai: '/api/v2/connectors/ai/',
  devices: '/api/v2/network/devices',
  jobs: '/api/v2/jobs',
  audit: '/api/v2/audit',
};
export const recovery = signal(''),
  pendingRecovery = signal(false);
export const refresh = signal(0),
  notice = signal(''),
  catalog = signal<Catalog | undefined>(undefined);
export const locked = () => !catalog.value?.mutations || catalog.value.readOnly;
export function reload() {
  refresh.value++;
}
let toast: number;
export function notify(message: string) {
  notice.value = message;
  clearTimeout(toast);
  toast = window.setTimeout(() => (notice.value = ''), 5000);
}

export async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  const response = await fetch(path, { cache: 'no-store', credentials: 'same-origin', ...options });
  const json = await response.json().catch(() => null);
  if (!response.ok)
    throw Error(json?.error || json?.message || 'Request failed (' + response.status + ')');
  if (!response.headers.get('content-type')?.includes('application/json'))
    throw Error('Expected JSON. Check your session.');
  return json;
}
export type Change = { path: string; method?: 'POST' | 'PUT' | 'DELETE'; body?: object };
type Result = {
  message?: string;
  warning?: string;
  result?: string;
  queued?: boolean;
  recovery_bundle?: string;
};
export async function mutate({ path, method = 'POST', body }: Change, reason: string) {
  if (locked()) throw Error('Read-only mode');
  // Pass 1 extracts the reason before decoding strict domain payloads.
  const sensitive = path === paths.connect || path === paths.vault + '/connect';
  if (sensitive) pendingRecovery.value = true;
  try {
    const result = await request<Result>(path, {
      method,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ...body, reason: reason.trim() }),
    });
    if (result.recovery_bundle) recovery.value = result.recovery_bundle;
    notify(
      result.warning ||
        result.message ||
        result.result ||
        (result.queued ? 'Job queued' : 'Request completed'),
    );
    reload();
  } finally {
    if (sensitive) pendingRecovery.value = false;
  }
}
export type Resource<T> = { path: string; data?: T; error?: string };
export function useResource<T>(path: string, poll = 0) {
  const [state, set] = useState<Resource<T>>({ path });
  const version = refresh.value;
  useEffect(() => {
    let stopped = false,
      timer: number;
    const controller = new AbortController();
    async function read() {
      try {
        const data = await request<T>(path, { signal: controller.signal });
        if (!stopped) set({ path, data });
      } catch (e) {
        if (!stopped)
          set((prev) => ({ path, data: prev.path === path ? prev.data : undefined, error: String(e) }));
      }
      if (!stopped && poll) timer = window.setTimeout(read, poll);
    }
    void read();
    return () => {
      stopped = true;
      controller.abort();
      clearTimeout(timer);
    };
  }, [path, version, poll]);
  return state.path === path ? state : ({ path } as Resource<T>);
}
