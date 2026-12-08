import { useEffect, useState } from 'preact/hooks';
import { catalog, catalogError, mutationBusy, submitScope, scopeErrors, scopes, auditItems, auditError, overview } from '../src/store';
import type { AliasDescriptor, ScopeState, ScopeView } from './types';
import { Code, EmptyState, PaginationBar, StatusChip } from './Shared';
import { api } from './api';
import { WatchdogPage } from './Watchdog';
import { CudyCyclesCard } from './CudyCycles';
import { href } from './router';
import type { SignalAccount, SignalSender } from './types';

function validAliasName(name: string): boolean {
  return /^[a-z0-9][a-z0-9._-]{0,62}$/.test(name);
}

function blankAlias(): AliasDescriptor {
  return { direction: 'local', provider: 'ollama', model: '', data_class: 'A', fallback: { enabled: false }, budget_daily_usd: 0 };
}

interface AliasEditorProps {
  def: ScopeView;
  st: ScopeState;
}

function AliasEditor({ def, st }: AliasEditorProps) {
  const [aliases, setAliases] = useState<Record<string, AliasDescriptor>>(() => (st.doc?.aliases ?? {}));
  const [budget, setBudget] = useState<number>(st.doc?.router_budget_daily_usd ?? 0);
  const [breakerEnabled, setBreakerEnabled] = useState<boolean>(st.doc?.breaker_enabled ?? true);
  const [breakerAllowedFails, setBreakerAllowedFails] = useState<number>(st.doc?.breaker_allowed_fails ?? 0);
  const [breakerCooldown, setBreakerCooldown] = useState<number>(st.doc?.breaker_cooldown_seconds ?? 900);
  const [reason, setReason] = useState('');
  const [result, setResult] = useState<{ ok: boolean; msg: string } | null>(null);
  const [dirty, setDirty] = useState(false);
  const [newName, setNewName] = useState('');

  const readOnly = !!(catalog.value && catalog.value.readOnly);

  useEffect(() => {
    if (!dirty && st.version) {
      setAliases(st.doc?.aliases ?? {});
      setBudget(st.doc?.router_budget_daily_usd ?? 0);
      setBreakerEnabled(st.doc?.breaker_enabled ?? true);
      setBreakerAllowedFails(st.doc?.breaker_allowed_fails ?? 0);
      setBreakerCooldown(st.doc?.breaker_cooldown_seconds ?? 900);
    }
  }, [st.version]);

  const patch = (name: string, field: keyof AliasDescriptor, value: string | number | boolean | { enabled: boolean }) => {
    setAliases(prev => ({
      ...prev,
      [name]: {
        ...prev[name],
        ...(field === 'fallback' ? { fallback: { ...(prev[name]?.fallback ?? { enabled: false }), enabled: !!value } } : { [field]: value }),
      },
    }));
    setDirty(true);
    setResult(null);
  };

  const remove = (name: string) => {
    setAliases(prev => {
      const next = { ...prev };
      delete next[name];
      return next;
    });
    setDirty(true);
    setResult(null);
  };

  const add = () => {
    const name = newName.trim().toLowerCase();
    if (!name || !validAliasName(name)) { setResult({ ok: false, msg: 'Alias names must match [a-z0-9][a-z0-9._-]{0,62}' }); return; }
    if (aliases[name]) { setResult({ ok: false, msg: 'Alias already exists — edit it below.' }); return; }
    setAliases(prev => ({ ...prev, [name]: blankAlias() }));
    setNewName('');
    setDirty(true);
    setResult(null);
  };

  const submit = async () => {
    if (readOnly) { setResult({ ok: false, msg: 'Read-only mode: changes are refused.' }); return; }
    if (reason.trim().length < 8) { setResult({ ok: false, msg: 'A change reason of at least 8 characters is required (§7).' }); return; }
    try {
      await submitScope(def.name, {
        reason: reason.trim(),
        doc: {
          aliases,
          router_budget_daily_usd: budget,
          breaker_enabled: breakerEnabled,
          breaker_allowed_fails: breakerAllowedFails,
          breaker_cooldown_seconds: breakerCooldown,
        },
      });
      setResult({ ok: true, msg: 'Applied. Reloading…' });
      setDirty(false);
    } catch (error) {
      setResult({ ok: false, msg: error instanceof Error ? error.message : String(error) });
    }
  };

  const names = Object.keys(aliases).sort();
  const classA = (name: string) => aliases[name].data_class === 'A';

  return (
    <div>
      <div className="alias-header">
        {['Alias', 'Direction', 'Provider', 'Model', 'Class', 'Fallback', 'Budget $/day', ''].map(label => <span key={label}>{label}</span>)}
      </div>
      {!names.length && <EmptyState text="No runtime aliases yet — the bootstrap local aliases remain served." />}
      {names.map(name => {
        const a = aliases[name];
        const locked = classA(name);
        return (
          <div key={name} className="alias-row">
            <Code>{name}</Code>
            <select value={a.direction} disabled={readOnly || locked} onInput={e => patch(name, 'direction', (e.target as HTMLSelectElement).value)}>
              {['local', 'cloud', 'off'].map(o => <option key={o} value={o}>{o}</option>)}
            </select>
            <select value={a.provider} disabled={readOnly || locked} onInput={e => patch(name, 'provider', (e.target as HTMLSelectElement).value)}>
              {['ollama', 'openrouter', 'nvidia'].map(o => <option key={o} value={o}>{o}</option>)}
            </select>
            <input value={a.model} placeholder={a.direction === 'cloud' ? 'provider/model' : 'qwen2.5-coder:1.5b'} disabled={readOnly || locked} onInput={e => patch(name, 'model', (e.target as HTMLInputElement).value)} />
            <select value={a.data_class} disabled={readOnly} onInput={e => patch(name, 'data_class', (e.target as HTMLSelectElement).value)}>
              {['A', 'B', 'C'].map(o => <option key={o} value={o}>{o}</option>)}
            </select>
            <input type="checkbox" checked={a.fallback.enabled} disabled={readOnly || locked} onChange={e => patch(name, 'fallback', (e.target as HTMLInputElement).checked)} />
            <input type="number" min={0} step={0.01} value={a.budget_daily_usd} disabled={readOnly || locked} onInput={e => patch(name, 'budget_daily_usd', Number((e.target as HTMLInputElement).value) || 0)} />
            <button className="btn-link" type="button" disabled={readOnly} onClick={() => remove(name)}>✕</button>
          </div>
        );
      })}
      <div className="alias-row" style={{ gridTemplateColumns: 'minmax(90px, 1fr) 84px' }}>
        <input value={newName} placeholder="new-alias" disabled={readOnly} onInput={e => setNewName((e.target as HTMLInputElement).value)} />
        <button className="btn" type="button" disabled={readOnly} onClick={add}>Add</button>
      </div>
      <div className="settings-grid" style={{ marginTop: '16px' }}>
        <label className="setting-field">
          <span className="setting-label">Provider circuit breaker</span>
          <span className="toggle-row"><input type="checkbox" checked={breakerEnabled} disabled={readOnly} onChange={e => { setBreakerEnabled((e.target as HTMLInputElement).checked); setDirty(true); setResult(null); }} /><span>{breakerEnabled ? 'Enabled' : 'Disabled'}</span></span>
          <span className="setting-help">Cooldowns are applied by the gateway and affect all clients. Disabling requires an audited apply.</span>
        </label>
        <label className="setting-field">
          <span className="setting-label">Failures before cooldown</span>
          <input type="number" min={0} max={100} step={1} value={breakerAllowedFails} disabled={readOnly || !breakerEnabled} onInput={e => { setBreakerAllowedFails(Number((e.target as HTMLInputElement).value)); setDirty(true); setResult(null); }} />
          <span className="setting-help">0 opens after the first failed provider request; LiteLLM counts failures in a one-minute window.</span>
        </label>
        <label className="setting-field">
          <span className="setting-label">Cooldown duration</span>
          <input type="number" min={1} max={86400} step={1} value={breakerCooldown} disabled={readOnly || !breakerEnabled} onInput={e => { setBreakerCooldown(Number((e.target as HTMLInputElement).value)); setDirty(true); setResult(null); }} />
          <span className="setting-help">Seconds a failed deployment is skipped before recovery is attempted.</span>
        </label>
      </div>
      <div className="control-actions">
        <label className="control-note">Router daily budget (USD):
          <input className="budget-field" type="number" min={0} step={0.01} value={budget} disabled={readOnly} onInput={e => { setBudget(Number((e.target as HTMLInputElement).value) || 0); setDirty(true); setResult(null); }} />
          <span className="setting-help"> Breaker-only edits apply hot. Alias, fallback, or model changes still require a controlled gateway rollout.</span>
        </label>
        <div className="actions-right">
          <textarea className="kd-reason" placeholder="Change reason (required; explains what changes and why)" value={reason} disabled={readOnly} onInput={e => setReason((e.target as HTMLTextAreaElement).value)} />
          <button className="btn primary" type="button" disabled={readOnly || mutationBusy.value || reason.trim().length < 8} onClick={() => void submit()}>
            Apply routing change
          </button>
        </div>
      </div>
      {result && (
        <p className={result.ok ? 'control-ok' : 'control-error'}>{result.msg}</p>
      )}
    </div>
  );
}

interface KeyEditorProps {
  def: ScopeView;
  st: ScopeState;
}

interface DocumentEditorProps {
  def: ScopeView;
  st: ScopeState;
}

function DocumentEditor({ def, st }: DocumentEditorProps) {
  const [values, setValues] = useState<Record<string, any>>(() => ({ ...(st.doc ?? {}) }));
  const [reason, setReason] = useState('');
  const [result, setResult] = useState<{ ok: boolean; msg: string } | null>(null);
  const [dirty, setDirty] = useState(false);
  const readOnly = !!(catalog.value && catalog.value.readOnly);

  useEffect(() => {
    if (!dirty) setValues({ ...(st.doc ?? {}) });
  }, [st.version, st.source]);

  const patch = (name: string, value: any) => {
    setValues(previous => ({ ...previous, [name]: value }));
    setDirty(true);
    setResult(null);
  };

  const submit = async () => {
    if (readOnly) { setResult({ ok: false, msg: 'Read-only mode: changes are refused.' }); return; }
    if (reason.trim().length < 8) { setResult({ ok: false, msg: 'A change reason of at least 8 characters is required (§7).' }); return; }
    try {
      const out = await submitScope(def.name, { reason: reason.trim(), doc: values });
      setResult({ ok: true, msg: out.message || 'Settings applied and audited.' });
      setDirty(false);
      setReason('');
    } catch (error) {
      setResult({ ok: false, msg: error instanceof Error ? error.message : String(error) });
    }
  };

  return (
    <div>
      <div className="settings-grid">
        {def.fields.map(field => (
          <label className={`setting-field ${field.type === 'longtext' ? 'wide' : ''}`} key={field.name}>
            <span className="setting-label">{field.label}{field.required ? ' *' : ''}</span>
            {field.type === 'enum' ? (
              <select value={String(values[field.name] ?? field.default ?? '')} disabled={readOnly} onInput={e => patch(field.name, (e.target as HTMLSelectElement).value)}>
                {(field.options ?? []).map(option => <option key={option} value={option}>{option}</option>)}
              </select>
            ) : field.type === 'bool' ? (
              <span className="toggle-row"><input type="checkbox" checked={!!values[field.name]} disabled={readOnly} onChange={e => patch(field.name, (e.target as HTMLInputElement).checked)} /><span>{values[field.name] ? 'Enabled' : 'Disabled'}</span></span>
            ) : field.type === 'longtext' ? (
              <textarea value={String(values[field.name] ?? '')} disabled={readOnly} maxLength={4000} onInput={e => patch(field.name, (e.target as HTMLTextAreaElement).value)} />
            ) : (
              <input type={field.type === 'number' ? 'number' : 'text'} value={values[field.name] ?? ''} min={field.min} max={field.max} step={field.type === 'number' ? (field.step ?? 1) : undefined} disabled={readOnly} onInput={e => patch(field.name, field.type === 'number' ? Number((e.target as HTMLInputElement).value) : (e.target as HTMLInputElement).value)} />
            )}
            {field.help && <span className="setting-help">{field.help}{field.unit ? ` (${field.unit})` : ''}</span>}
          </label>
        ))}
      </div>
      <div className="control-actions document-actions">
        <span className="apply-mode"><StatusChip tone="ok">hot reload</StatusChip> {def.name === 'watchdog' ? 'Used on the next Watchdog check' : 'Observed by the bot in about 10 seconds'}</span>
        <div className="actions-right">
          <textarea className="kd-reason" placeholder="Change reason (required and audited)" value={reason} disabled={readOnly} onInput={e => setReason((e.target as HTMLTextAreaElement).value)} />
          <button className="btn primary" type="button" disabled={readOnly || mutationBusy.value || !dirty || reason.trim().length < 8} onClick={() => void submit()}>Apply {def.name === 'watchdog' ? 'Watchdog' : 'Signal'} settings</button>
        </div>
      </div>
      {result && <p className={result.ok ? 'control-ok' : 'control-error'}>{result.msg}</p>}
    </div>
  );
}

function KeyEditor({ def, st }: KeyEditorProps) {
  const [value, setValue] = useState('');
  const [reason, setReason] = useState('');
  const [result, setResult] = useState<{ ok: boolean; msg: string } | null>(null);
  const readOnly = !!(catalog.value && catalog.value.readOnly);
  const isAllowlist = def.name === 'signal.allowed-numbers';
  const isOpenRouter = def.name === 'keys.openrouter';
  const [providerStatus, setProviderStatus] = useState<import('./types').ProviderStatus | null>(null);

  const refreshProviderStatus = async () => {
    if (!isOpenRouter) return;
    try { setProviderStatus(await api.openRouterStatus()); }
    catch (error) { setProviderStatus({ state: 'unknown', checkedAt: '', freeTier: false, message: error instanceof Error ? error.message : String(error) }); }
  };
  useEffect(() => { void refreshProviderStatus(); }, [isOpenRouter]);

  const submit = async () => {
    if (readOnly) { setResult({ ok: false, msg: 'Read-only mode: changes are refused.' }); return; }
    if (value.trim().length < 4) { setResult({ ok: false, msg: 'A non-trivial key value is required.' }); return; }
    if (reason.trim().length < 8) { setResult({ ok: false, msg: 'A change reason of at least 8 characters is required (§7).' }); return; }
    try {
      const out = await submitScope(def.name, { value: value.trim(), reason: reason.trim() });
      setResult({ ok: true, msg: out.message || 'Key updated and audited.' });
      setValue('');
      setReason('');
      if (isOpenRouter) await refreshProviderStatus();
    } catch (error) {
      setResult({ ok: false, msg: error instanceof Error ? error.message : String(error) });
    }
  };

  return (
    <div>
      <div className="locks">
        <span className={`lock-chip ${st.set ? 'set' : 'empty'}`}>{st.set ? 'set' : 'not set'}</span>
        {st.set && (
          <>
            <span className="lock-chip">sha256 {st.checksum}</span>
            {!isAllowlist && <span className="masked-value">{st.last4}</span>}
          </>
        )}
      </div>
      {isOpenRouter && providerStatus && (
        <div className="provider-health">
          <StatusChip tone={providerStatus.state === 'healthy' ? 'ok' : providerStatus.state === 'not_configured' ? 'neutral' : 'warn'}>{providerStatus.state.replace('_', ' ')}</StatusChip>
          <span>{providerStatus.message}</span>
          {providerStatus.activationState && (
            <StatusChip tone={providerStatus.activationState === 'reachable' ? 'ok' : 'warn'}>
              activation {providerStatus.activationState.replace('_', ' ')}
            </StatusChip>
          )}
          {providerStatus.activationMessage && <span>{providerStatus.activationMessage}</span>}
          {providerStatus.expiresAt && <span>Expires {new Date(providerStatus.expiresAt).toLocaleString()}</span>}
          {providerStatus.limitRemaining !== undefined && <span>Limit remaining ${providerStatus.limitRemaining.toFixed(2)}</span>}
          <button className="btn-link" type="button" onClick={() => void refreshProviderStatus()}>Check now</button>
        </div>
      )}
      <label className="sr-only" htmlFor={`keyValue_${def.name}`}>New value</label>
      <input
        id={`keyValue_${def.name}`}
        className="kd-field"
        type="password"
        placeholder={isAllowlist ? 'Phone numbers, separated by commas or new lines (write-only)' : 'New key value (write-only — never shown again)'}
        value={value}
        disabled={readOnly}
        onInput={e => { setValue((e.target as HTMLInputElement).value); setResult(null); }}
      />
      <label className="sr-only" htmlFor={`keyReason_${def.name}`}>Change reason</label>
      <textarea
        id={`keyReason_${def.name}`}
        className="kd-reason"
        placeholder="Change reason (required, audited §7)"
        value={reason}
        disabled={readOnly}
        onInput={e => { setReason((e.target as HTMLTextAreaElement).value); setResult(null); }}
      />
      <button
        className="btn primary"
        type="button"
        disabled={readOnly || mutationBusy.value || value.trim().length < 4 || reason.trim().length < 8}
        onClick={() => void submit()}
      >
        {isAllowlist ? 'Replace allowed numbers' : isOpenRouter ? 'Validate & activate' : 'Rotate key'}
      </button>
      {result && <p className={result.ok ? 'control-ok' : 'control-error'}>{result.msg}</p>}
    </div>
  );
}

function ControlItem({ def }: { def: ScopeView }) {
  if (def.name === 'watchdog') return <section className="control-item"><h3>{def.title}</h3><p>{def.help}</p><a className="btn" href={href('watchdog')}>Open Watchdog policy</a></section>;
  const st = scopes.value[def.name];
  const err = scopeErrors.value[def.name];
  if (err) {
    return (
      <section className="control-item" data-scope={def.name}>
        <div className="control-item-head">
          <div><h3 className="control-item-title">{def.title}</h3><p className="control-item-help">{def.help}</p></div>
          <span className="control-note">read-only mode</span>
        </div>
        <p className="control-error">load failed: {err}</p>
      </section>
    );
  }
  if (!st) {
    return (
      <section className="control-item" data-scope={def.name}>
        <div className="control-item-head">
          <div><h3 className="control-item-title">{def.title}</h3><p className="control-item-help">{def.help}</p></div>
        </div>
        <EmptyState text="Loading scope state…" />
      </section>
    );
  }
  return (
    <section className="control-item" data-scope={def.name}>
      <div className="control-item-head">
        <div><h3 className="control-item-title">{def.title}</h3><p className="control-item-help">{def.help}</p></div>
        <span className="control-note">{catalog.value?.readOnly ? 'Read-only mode' : 'Operator mode'}</span>
      </div>
      {def.masked ? <KeyEditor def={def} st={st} /> : def.aliasSchema ? <AliasEditor def={def} st={st} /> : def.fields.length ? <DocumentEditor def={def} st={st} /> : <EmptyState text="Read-only scope without an editor" />}
    </section>
  );
}

function Audit() {
  const items = auditItems.value;
  const err = auditError.value;
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = useState(10);
  const totalPages = Math.max(1, Math.ceil(items.length / perPage));
  const safePage = Math.min(page, totalPages);
  const start = (safePage - 1) * perPage;
  const slice = items.slice(start, start + perPage);
  return (
    <>
      <section className="panel" id="auditPanel">
        <div className="panel-header">
          <div><h2 className="panel-title">Recent changes</h2><p className="panel-caption">The last 50 entries from the append-only audit_log</p></div>
          <span className="section-count">{items.length ? `${items.length} shown` : '0 events'}</span>
        </div>
        <div className="panel-body">
          {err ? (
            <EmptyState text={`Audit log could not be read: ${err}`} icon="⚠" />
          ) : (
            <table>
              <thead>
                <tr>{['Scope', 'Field', 'Reason', 'before → after', 'Type'].map(label => <th key={label} scope="col">{label}</th>)}</tr>
              </thead>
              <tbody>
                {slice.length ? slice.map(item => (
                  <tr key={item.id}>
                    <td><Code>{item.scope}</Code></td>
                    <td>{item.field}</td>
                    <td><Code>{item.reason || ''}</Code></td>
                    <td>{(item.before && item.before !== 'null' ? String(item.before).slice(0, 60) : '—')} → {(item.after && item.after !== 'null' ? String(item.after).slice(0, 60) : '—')}</td>
                    <td>{item.reason && item.reason.startsWith('R:') ? <StatusChip tone="warn">R</StatusChip> : <StatusChip tone="ok">C</StatusChip>}</td>
                  </tr>
                )) : <tr><td colSpan={5}><EmptyState text="No audit events yet — every runtime change will be recorded here." /></td></tr>}
              </tbody>
            </table>
          )}
          {!err && items.length > perPage && (
            <PaginationBar total={items.length} page={safePage} perPage={perPage} totalPages={totalPages} onPage={setPage} onPerPage={setPerPage} />
          )}
        </div>
      </section>
    </>
  );
}

export function ControlSection() {
  const defs = (catalog.value?.scopes ?? []).filter(def => def.section !== 'signal');
  const err = catalogError.value;

  return (
    <section className="panel" id="control">
      <div className="panel-header">
        <div><h2 className="panel-title">Runtime control</h2><p className="panel-caption">Watchdog settings, gateway routing, and provider keys. Every change is audited (§7).</p></div>
        <span className="section-count">{(catalog.value && !catalog.value.readOnly) ? 'audited changes enabled' : 'read-only'}</span>
      </div>
      <div className="panel-body">
        {err ? (
          <EmptyState text={`Control surface unavailable: ${err}`} icon="⚠" />
        ) : !catalog.value ? (
          <EmptyState text="Loading control surface…" />
        ) : (
          <div className="control-stack">
            {defs.map(def => <ControlItem key={def.name} def={def} />)}
            <CudyCyclesCard readOnly={catalog.value.readOnly} />
          </div>
        )}
      </div>
    </section>
  );
}

export function ControlPage() {
  return <ControlSection />;
}

export function ControlScopePage({ scopeName }: { scopeName: string }) {
  if (scopeName === 'watchdog') return <WatchdogPage />;
  const err = catalogError.value;
  if (err && !catalog.value) return <EmptyState text={`Control surface unavailable: ${err}`} icon="⚠" />;
  if (!catalog.value) return <EmptyState text="Loading control surface…" icon="⌁" />;
  const def = catalog.value?.scopes.find(d => d.name === scopeName);
  if (!def) return <EmptyState text={`Unknown scope: ${scopeName}`} icon="⚠" />;
  return (
    <section className="panel" id="control">
      <div className="panel-header">
        <div><h2 className="panel-title">{def.title}</h2><p className="panel-caption">{def.help}</p></div>
        <span className="section-count">{def.masked ? 'write-only secret' : 'audited change'}</span>
      </div>
      <div className="panel-body">
        <div className="control-stack">
          <ControlItem def={def} />
        </div>
      </div>
    </section>
  );
}

export function AuditPage() {
  return <Audit />;
}

function SignalAccountManager() {
  const [accounts, setAccounts] = useState<SignalAccount[]>([]);
  const [loading, setLoading] = useState(true);
  const [linking, setLinking] = useState(false);
  const [reason, setReason] = useState('');
  const [message, setMessage] = useState<{ ok: boolean; text: string } | null>(null);
  const readOnly = !!catalog.value?.readOnly;

  const refresh = async () => {
    setLoading(true);
    try {
      const data = await api.signalAccounts();
      setAccounts(data.items ?? []);
      setMessage(null);
    } catch (error) {
      setMessage({ ok: false, text: error instanceof Error ? error.message : String(error) });
    } finally {
      setLoading(false);
    }
  };
  useEffect(() => { void refresh(); }, []);

  const activate = async (account: SignalAccount) => {
    if (reason.trim().length < 8) {
      setMessage({ ok: false, text: 'Enter a change reason of at least 8 characters.' });
      return;
    }
    try {
      const out = await api.activateSignalAccount(account.id, reason.trim());
      setMessage({ ok: true, text: String(out.message ?? 'Account activated.') });
      setReason('');
      await refresh();
    } catch (error) {
      setMessage({ ok: false, text: error instanceof Error ? error.message : String(error) });
    }
  };

  return (
    <section className="panel">
      <div className="panel-header">
        <div><h2 className="panel-title">Bot account</h2><p className="panel-caption">Link another Signal identity, verify it, then switch with a live transport reconnect.</p></div>
        <span className="section-count">{accounts.find(a => a.active)?.masked ?? 'No active account'}</span>
      </div>
      <div className="panel-body signal-operator-body">
        {loading ? <EmptyState text="Checking linked Signal accounts…" /> : (
          <div className="account-list">
            {accounts.map(account => (
              <div className={`account-card ${account.active ? 'active' : ''}`} key={account.id}>
                <div><strong>{account.masked}</strong><span>{account.active ? 'Active bot identity' : 'Linked and available'}</span></div>
                {account.active ? <StatusChip tone="ok">active</StatusChip> : <button className="btn btn-sm" disabled={readOnly || reason.trim().length < 8} onClick={() => void activate(account)}>Activate</button>}
              </div>
            ))}
            {!accounts.length && <EmptyState text="No Signal account was reported by signal-cli." />}
          </div>
        )}
        <div className="signal-action-row">
          <label><span className="setting-label">Change reason</span><input className="kd-field" value={reason} disabled={readOnly} placeholder="Why are you changing the active account?" onInput={e => setReason((e.target as HTMLInputElement).value)} /></label>
          <div className="signal-button-row">
            <button className="btn" type="button" onClick={() => void refresh()}>Refresh accounts</button>
            <button className="btn primary" type="button" disabled={readOnly} onClick={() => setLinking(v => !v)}>{linking ? 'Close linking' : 'Link another phone'}</button>
          </div>
        </div>
        {linking && (
          <div className="link-panel">
            <img src={`/api/signal/account/link?t=${Date.now()}`} alt="Signal linked-device QR code" />
            <div><strong>Scan with the phone that owns the new account</strong><p>Signal → Settings → Linked devices → Add. The QR is short-lived and is never stored. After scanning, select “Refresh accounts”, review the masked number, then activate it.</p><p className="warning-inline">This links LabOps as a secondary device. It does not register or replace the phone’s primary Signal installation.</p></div>
          </div>
        )}
        {message && <p className={message.ok ? 'control-ok' : 'control-error'}>{message.text}</p>}
      </div>
    </section>
  );
}

function SignalSenderManager() {
  const [items, setItems] = useState<SignalSender[]>([]);
  const [label, setLabel] = useState('');
  const [number, setNumber] = useState('');
  const [reason, setReason] = useState('');
  const [loading, setLoading] = useState(true);
  const [message, setMessage] = useState<{ ok: boolean; text: string } | null>(null);
  const readOnly = !!catalog.value?.readOnly;

  const refresh = async () => {
    setLoading(true);
    try {
      const data = await api.signalSenders();
      setItems(data.items ?? []);
    } catch (error) {
      setMessage({ ok: false, text: error instanceof Error ? error.message : String(error) });
    } finally {
      setLoading(false);
    }
  };
  useEffect(() => { void refresh(); }, []);

  const requireReason = () => {
    if (reason.trim().length >= 8) return true;
    setMessage({ ok: false, text: 'Enter a change reason of at least 8 characters.' });
    return false;
  };
  const add = async () => {
    if (!requireReason()) return;
    try {
      const out = await api.addSignalSender({ label: label.trim(), number: number.trim(), reason: reason.trim() });
      setMessage({ ok: true, text: String(out.message ?? 'Sender authorized.') });
      setLabel(''); setNumber(''); setReason('');
      await refresh();
    } catch (error) { setMessage({ ok: false, text: error instanceof Error ? error.message : String(error) }); }
  };
  const toggle = async (item: SignalSender) => {
    if (!requireReason()) return;
    try {
      await api.updateSignalSender(item.id, { label: item.label, enabled: !item.enabled, reason: reason.trim() });
      setReason(''); await refresh();
    } catch (error) { setMessage({ ok: false, text: error instanceof Error ? error.message : String(error) }); }
  };
  const remove = async (item: SignalSender) => {
    if (!requireReason() || !window.confirm(`Remove ${item.label} (${item.masked}) from authorized senders?`)) return;
    try {
      await api.removeSignalSender(item.id, reason.trim());
      setReason(''); await refresh();
    } catch (error) { setMessage({ ok: false, text: error instanceof Error ? error.message : String(error) }); }
  };

  return (
    <section className="panel">
      <div className="panel-header"><div><h2 className="panel-title">Authorized senders</h2><p className="panel-caption">Manage individual people without replacing a hidden CSV list. Numbers stay masked after saving.</p></div><span className="section-count">{items.filter(i => i.enabled).length} enabled</span></div>
      <div className="panel-body signal-operator-body">
        {loading ? <EmptyState text="Loading authorized senders…" /> : (
          <div className="sender-list">
            {items.map(item => (
              <div className="sender-row" key={item.id}>
                <div><strong>{item.label}</strong><span>{item.masked}</span></div>
                <StatusChip tone={item.enabled ? 'ok' : 'neutral'}>{item.enabled ? 'enabled' : 'paused'}</StatusChip>
                <button className="btn btn-sm" disabled={readOnly} onClick={() => void toggle(item)}>{item.enabled ? 'Pause' : 'Enable'}</button>
                <button className="btn btn-sm danger" disabled={readOnly} onClick={() => void remove(item)}>Remove</button>
              </div>
            ))}
            {!items.length && <EmptyState text="No authorized senders yet. Add your phone below." />}
          </div>
        )}
        <div className="sender-form">
          <label><span className="setting-label">Label</span><input className="kd-field" value={label} disabled={readOnly} placeholder="Personal phone" onInput={e => setLabel((e.target as HTMLInputElement).value)} /></label>
          <label><span className="setting-label">Phone number</span><input className="kd-field" type="tel" value={number} disabled={readOnly} placeholder="+218…" onInput={e => setNumber((e.target as HTMLInputElement).value)} /></label>
          <label className="sender-reason"><span className="setting-label">Change reason</span><input className="kd-field" value={reason} disabled={readOnly} placeholder="Required for add, pause, or removal" onInput={e => setReason((e.target as HTMLInputElement).value)} /></label>
          <button className="btn primary" disabled={readOnly || !label.trim() || !number.trim() || reason.trim().length < 8} onClick={() => void add()}>Authorize sender</button>
        </div>
        {message && <p className={message.ok ? 'control-ok' : 'control-error'}>{message.text}</p>}
      </div>
    </section>
  );
}

export function SignalPage() {
  const defs = (catalog.value?.scopes ?? []).filter(def => def.section === 'signal');
  const workload = overview.value?.workloads.find(item => item.namespace === 'integrations' && item.name === 'signal-bot');
  const state = scopes.value['signal-bot'];
  return (
    <>
      <section className="signal-status-grid" aria-label="Signal Bot status">
        <div className="stat-card"><div className="stat-label">Workload</div><div className="signal-stat-value">{workload ? `${workload.ready}/${workload.desired} ready` : 'Unavailable'}</div><div className="stat-note">integrations/signal-bot</div></div>
        <div className="stat-card"><div className="stat-label">Settings activation</div><div className="signal-stat-value">Hot reload</div><div className="stat-note">No deployment restart</div></div>
        <div className="stat-card"><div className="stat-label">Live source</div><div className="signal-stat-value">{state?.source ? 'Connected' : 'Loading'}</div><div className="stat-note truncate">{state?.source ?? 'Waiting for ConfigMap'}</div></div>
      </section>
      <SignalAccountManager />
      <SignalSenderManager />
      <section className="panel">
        <div className="panel-header"><div><h2 className="panel-title">Signal Bot settings</h2><p className="panel-caption">Validated operational settings and write-only access control. Every change has an audit reason.</p></div><span className="section-count">live configuration</span></div>
        <div className="panel-body"><div className="control-stack">{defs.map(def => <ControlItem key={def.name} def={def} />)}</div></div>
      </section>
    </>
  );
}
