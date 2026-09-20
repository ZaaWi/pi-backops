import type {
  AuditResponse,
  ControlCatalog,
  ControlResult,
  Overview,
  ScopeState,
} from './types';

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

export const api = {
  overview: () => getJSON<Overview>('/api/overview'),
  control: () => getJSON<ControlCatalog>('/api/control'),
  scope: (name: string) => getJSON<ScopeState>(`/api/control/${encodeURIComponent(name)}`),
  audit: () => getJSON<AuditResponse>('/api/control/audit'),
  put: (name: string, body: Record<string, unknown>) =>
    putJSON<ControlResult>(`/api/control/${encodeURIComponent(name)}`, body),
};