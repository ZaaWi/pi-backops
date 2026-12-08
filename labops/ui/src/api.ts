import type {
  AuditResponse,
  ControlCatalog,
  ControlResult,
  CudyCycleLedger,
  Overview,
  ScopeState,
  SignalAccountsResponse,
  SignalSendersResponse,
  ProviderStatus,
  WatchdogSnapshot,
  WatchdogState,
  WatchdogPolicy,
} from './types';

export const auditReasonLength = (reason: string) => Array.from(reason.trim()).length;

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function getJSON<T>(url: string): Promise<T> {
  const response = await fetch(url, { cache: 'no-store' });
  if (!response.ok) {
    const body = await response.json().catch(() => ({}));
    throw new ApiError(response.status, (body && body.error) || `HTTP ${response.status}`);
  }
  return response.json() as Promise<T>;
}

async function putJSON<T>(url: string, body: Record<string, unknown>): Promise<T> {
  const response = await fetch(url, {
    method: 'PUT',
    cache: 'no-store',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!response.ok) {
    const data = await response.json().catch(() => ({}));
    throw new ApiError(response.status, (data && (data.error || data.message)) || `HTTP ${response.status}`);
  }
  return response.json() as Promise<T>;
}

async function mutateJSON<T>(method: 'POST' | 'PUT' | 'DELETE', url: string, body: Record<string, unknown>): Promise<T> {
  const response = await fetch(url, {
    method,
    cache: 'no-store',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!response.ok) {
    const data = await response.json().catch(() => ({}));
    throw new ApiError(response.status, (data && (data.error || data.message)) || `HTTP ${response.status}`);
  }
  return response.json() as Promise<T>;
}

export const api = {
  cudyCycles: () => getJSON<CudyCycleLedger>('/api/control/cudy-cycles'),
  addCudyCycle: (body: Record<string, unknown>) =>
    mutateJSON<CudyCycleLedger>('POST', '/api/control/cudy-cycles', body),
  editCudyCycle: (body: Record<string, unknown>) =>
    mutateJSON<CudyCycleLedger>('PUT', '/api/control/cudy-cycles', body),
  deleteCudyCycle: (id: string, body: Record<string, unknown>) =>
    mutateJSON<CudyCycleLedger>('DELETE', `/api/control/cudy-cycles?id=${encodeURIComponent(id)}`, body),
  recomputeCudyCycle: (body: Record<string, unknown>) =>
    mutateJSON<CudyCycleLedger>('POST', '/api/control/cudy-cycles/recompute', body),
  renewCudyCycle: (body: Record<string, unknown>) =>
    mutateJSON<CudyCycleLedger>('POST', '/api/control/cudy-cycles/renew', body),
  watchdog: () => getJSON<WatchdogState>('/api/watchdog'),
  saveWatchdog: (policy: WatchdogPolicy, reason: string, version: number) => putJSON<ControlResult>('/api/watchdog', { policy, reason, version }),
  testAlert: (reason: string) => mutateJSON<{ message: string }>('POST', '/api/alerts/test', { reason }),
  alerts: () => getJSON<WatchdogSnapshot>('/api/alerts'),
  overview: () => getJSON<Overview>('/api/overview'),
  control: () => getJSON<ControlCatalog>('/api/control'),
  scope: (name: string) => getJSON<ScopeState>(`/api/control/${encodeURIComponent(name)}`),
  audit: () => getJSON<AuditResponse>('/api/control/audit'),
  put: (name: string, body: Record<string, unknown>) =>
    putJSON<ControlResult>(`/api/control/${encodeURIComponent(name)}`, body),
  signalSenders: () => getJSON<SignalSendersResponse>('/api/signal/senders'),
  addSignalSender: (body: Record<string, unknown>) => mutateJSON<Record<string, unknown>>('POST', '/api/signal/senders', body),
  updateSignalSender: (id: string, body: Record<string, unknown>) => mutateJSON<Record<string, unknown>>('PUT', `/api/signal/senders/${encodeURIComponent(id)}`, body),
  removeSignalSender: (id: string, reason: string) => mutateJSON<Record<string, unknown>>('DELETE', `/api/signal/senders/${encodeURIComponent(id)}`, { reason }),
  signalAccounts: () => getJSON<SignalAccountsResponse>('/api/signal/account'),
  activateSignalAccount: (accountId: string, reason: string) => mutateJSON<Record<string, unknown>>('PUT', '/api/signal/account/activate', { accountId, reason }),
  openRouterStatus: () => getJSON<ProviderStatus>('/api/providers/openrouter'),
};
