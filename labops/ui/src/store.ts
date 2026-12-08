import { computed, signal } from '@preact/signals';
import { api } from './api';
import type { WatchdogState, WatchdogSnapshot, AuditRow, ControlCatalog, ControlResult, CudyCycleLedger, Overview, ScopeState, ScopeView } from './types';

// Global keyed state — one signal per domain section. UI components subscribe
// declaratively; nothing is mutated by direct DOM access.

export const watchdogState = signal<WatchdogState | null>(null);
export const alerts = signal<WatchdogSnapshot | null>(null);
export const alertsError = signal<string | null>(null);
let alertsLoading = false;
export async function refreshAlerts(): Promise<void> {
  if (alertsLoading) return;
  alertsLoading = true;
  try { const data = await api.watchdog(); watchdogState.value = data; alerts.value = data; alertsError.value = null; }
  catch (error) { alertsError.value = error instanceof Error ? error.message : String(error); }
  finally { alertsLoading = false; }
}

export const cudyCycles = signal<CudyCycleLedger | null>(null);
export const cudyCyclesLoading = signal(false);
export const cudyCyclesError = signal<string | null>(null);

export function acceptCudyCycles(ledger: CudyCycleLedger): void {
  if (ledger.version >= (cudyCycles.value?.version ?? 0)) cudyCycles.value = ledger;
}

export async function refreshCudyCycles(): Promise<void> {
  if (cudyCyclesLoading.value) return;
  cudyCyclesLoading.value = true;
  cudyCyclesError.value = null;
  try { acceptCudyCycles(await api.cudyCycles()); }
  catch (error) { cudyCyclesError.value = error instanceof Error ? error.message : String(error); }
  finally { cudyCyclesLoading.value = false; }
}

export const overview = signal<Overview | null>(null);
export const overviewError = signal<string | null>(null);
export const overviewLoading = signal(false);
export const lastRefreshedAt = signal<Date | null>(null);

export const searchTerm = signal('');

export const catalog = signal<ControlCatalog | null>(null);
export const catalogError = signal<string | null>(null);

export const scopes = signal<Record<string, ScopeState>>({});
export const scopeErrors = signal<Record<string, string>>({});

export const auditItems = signal<AuditRow[]>([]);
export const auditError = signal<string | null>(null);

export const mutationBusy = signal(false);

export const connected = computed(() => !overviewError.value);
export const readOnly = computed(() => catalog.value?.readOnly ?? true);

const scopeStates = signal<Record<string, ScopeView>>({});

export async function refreshOverview(): Promise<void> {
  if (overviewLoading.value) return;
  overviewLoading.value = true;
  overviewError.value = null;
  try {
    overview.value = await api.overview();
    lastRefreshedAt.value = new Date();
  } catch (error) {
    overviewError.value = error instanceof Error ? error.message : String(error);
  } finally {
    overviewLoading.value = false;
  }
}

export async function refreshControl(): Promise<void> {
  catalogError.value = null;
  try {
    catalog.value = await api.control();
  } catch (error) {
    catalogError.value = error instanceof Error ? error.message : String(error);
    return;
  }
  const defs = new Map((catalog.value?.scopes ?? []).map(s => [s.name, s]));
  scopeStates.value = Object.fromEntries(defs);
  const next: Record<string, ScopeState> = {};
  const nextErrors: Record<string, string> = {};
  await Promise.all(
    [...defs.keys()].map(async name => {
      try {
        next[name] = await api.scope(name);
      } catch (error) {
        nextErrors[name] = error instanceof Error ? error.message : String(error);
      }
    }),
  );
  scopes.value = next;
  scopeErrors.value = nextErrors;
  await refreshAudit();
}

export async function refreshAudit(): Promise<void> {
  auditError.value = null;
  try {
    const data = await api.audit();
    auditItems.value = data.items ?? [];
  } catch (error) {
    auditError.value = error instanceof Error ? error.message : String(error);
  }
}

export async function submitScope(name: string, body: Record<string, unknown>): Promise<ControlResult> {
  mutationBusy.value = true;
  try {
    const result = await api.put(name, body);
    await Promise.all([refreshControl(), refreshAlerts()]);
    return result;
  } finally {
    mutationBusy.value = false;
  }
}

export function refreshAll(): void {
  void refreshAlerts();
  void refreshOverview();
  void refreshControl();
}

export function scopeState(name: string): ScopeState | null {
  return scopes.value[name] ?? null;
}

export function scopeView(name: string): ScopeView | null {
  return scopeStates.value[name] ?? null;
}