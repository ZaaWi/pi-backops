import type {
  AuditResponse,
  JobsPage,
  CassettoStatus,
  BackupOverview,
  CredentialStatus,
  CredentialResult,
  ControlCatalog,
  ControlResult,
  CudyCycleLedger,
  Overview,
  ScopeState,
  SignalAccountsResponse,
  SignalSendersResponse,
  ProviderStatus,
  WatchdogState,
  WatchdogPolicy,
} from './types';

export const auditReasonLength = (reason: string) => Array.from(reason.trim()).length;

class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function getJSON<T>(url: string, reason?: string, headers: Record<string, string> = {}): Promise<T> {
  const response = await fetch(url, { cache: 'no-store', redirect: 'error', headers: reason ? { ...headers, 'X-Audit-Reason': reason } : headers });
  if (!response.ok) {
    const body = await response.json().catch(() => ({}));
    throw new ApiError(response.status, (body && body.error) || `HTTP ${response.status}`);
  }
  return response.json() as Promise<T>;
}

async function mutateJSON<T>(method: 'POST' | 'PUT' | 'DELETE', url: string, body: Record<string, unknown>): Promise<T> {
  if (body.reason === undefined) {
    const reason = window.prompt('Why are you making this change? Enter at least four characters. Do not include credentials.')?.trim();
    if (!reason || auditReasonLength(reason) < 4) throw new Error('Change cancelled. An audit reason is required.');
    body = { ...body, reason };
  }
  const response = await fetch(url, {
    method,
    redirect: 'error',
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
  jobs: (filter: string, page: number) =>
    getJSON<JobsPage>('/api/jobs?' + new URLSearchParams({
      [filter === 'failed' ? 'status' : 'source']: filter, page: String(page),
    })),
  cancelJob: (id: string) => mutateJSON('POST', '/api/jobs/' + encodeURIComponent(id) + '/cancel', {}),
  cassetto: () => getJSON<CassettoStatus>('/api/cassetto/status'),
  connectCassetto: (body: Record<string, unknown>) =>
    mutateJSON<{ recovery_bundle: string }>('POST', '/api/cassetto/connect', body),
  changeCassetto: (path: 'policy' | 'actions' | 'connect' | 'verify', body: Record<string, unknown>) =>
    mutateJSON<{ queued?: boolean }>(path === 'policy' ? 'PUT' : 'POST', '/api/cassetto/' + path, body),
  credentialStatus: () =>
    getJSON<CredentialStatus>('/api/backups/credentials/status', 'Inspect backup credential status'),
  googleSignIn: (id: string, secret: string) =>
    getJSON<{ url: string }>('/api/backups/oauth/google/url?client_id=' + encodeURIComponent(id),
      'Start Google Drive sign-in', { 'X-OAuth-Client-Secret': secret }),
  connectRemote: (body: Record<string, unknown>) =>
    mutateJSON<CredentialResult>('POST', '/api/backups/credentials/connect', body),
  testRepository: (reason: string) =>
    mutateJSON<{ queued: boolean }>('POST', '/api/backups/credentials/test', { reason }),
  backups: () => getJSON<BackupOverview>('/api/backups/overview'),
  changeBackup: (path: string, body: Record<string, unknown>, method: 'PUT' | 'POST') =>
    mutateJSON<{ result: string }>(method, '/api/backups/' + path, body),
  cudyCycles: () => getJSON<CudyCycleLedger>('/api/control/cudy-cycles'),
  watchdog: () => getJSON<WatchdogState>('/api/watchdog'),
  saveWatchdog: (policy: WatchdogPolicy, reason: string, version: number) => mutateJSON<ControlResult>('PUT', '/api/watchdog', { policy, reason, version }),
  testAlert: (reason: string) => mutateJSON<{ message: string }>('POST', '/api/alerts/test', { reason }),
  overview: () => getJSON<Overview>('/api/overview'),
  control: () => getJSON<ControlCatalog>('/api/control'),
  scope: (name: string) => getJSON<ScopeState>(`/api/control/${encodeURIComponent(name)}`),
  audit: () => getJSON<AuditResponse>('/api/control/audit'),
  put: (name: string, body: Record<string, unknown>) =>
    mutateJSON<ControlResult>('PUT', `/api/control/${encodeURIComponent(name)}`, body),
  signalSenders: () => getJSON<SignalSendersResponse>('/api/signal/senders'),
  addSignalSender: (body: Record<string, unknown>) => mutateJSON<Record<string, unknown>>('POST', '/api/signal/senders', body),
  updateSignalSender: (id: string, body: Record<string, unknown>) => mutateJSON<Record<string, unknown>>('PUT', `/api/signal/senders/${encodeURIComponent(id)}`, body),
  removeSignalSender: (id: string, reason: string) => mutateJSON<Record<string, unknown>>('DELETE', `/api/signal/senders/${encodeURIComponent(id)}`, { reason }),
  signalAccounts: () => getJSON<SignalAccountsResponse>('/api/signal/account'),
  activateSignalAccount: (accountId: string, reason: string) => mutateJSON<Record<string, unknown>>('PUT', '/api/signal/account/activate', { accountId, reason }),
  openRouterStatus: () => getJSON<ProviderStatus>('/api/providers/openrouter'),
};
