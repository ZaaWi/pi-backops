import { useEffect, useState } from 'preact/hooks';
import { api } from './api';
import { alertsError, refreshAlerts, refreshAudit, watchdogState } from './store';
import { EmptyState, StatusChip } from './Shared';
import type { Severity, WatchdogPolicy, WatchdogRuleConfig } from './types';

const severities: Severity[] = ['critical', 'warning', 'info'];
const groups = [{ id: 'cudy', label: 'Cudy router' }, { id: 'sensors', label: 'Sensors & pipeline' }, { id: 'cluster', label: 'Cluster' }];
const clone = (policy: WatchdogPolicy): WatchdogPolicy => ({ ...policy, rules: Object.fromEntries(Object.entries(policy.rules).map(([id, rule]) => [id, { ...rule }])) });
const rank = (severity: Severity) => severities.length - severities.indexOf(severity);

export function WatchdogPage() {
  const data = watchdogState.value;
  const [draft, setDraft] = useState<WatchdogPolicy | null>(data ? clone(data.policy) : null);
  const [version, setVersion] = useState(data?.version ?? 0);
  const [dirty, setDirty] = useState(false);
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState<{ ok: boolean; message: string } | null>(null);
  useEffect(() => { if (data && !dirty) { setDraft(clone(data.policy)); setVersion(data.version); } }, [data?.version, data?.policy]);
  if (!data || !draft) return <EmptyState text={alertsError.value ? `Watchdog unavailable: ${alertsError.value}` : 'Loading Watchdog policy…'} />;
  const readOnly = data.readOnly;
  const checks = new Map(data.checks.map(check => [check.rule_id || check.key, check]));
  const muted = data.policy.muted_until > Date.now() / 1000;
  const selector = ['all', 'self'].includes(draft.recipients) ? draft.recipients : 'custom';
  const patch = (change: Partial<WatchdogPolicy>) => { setDraft(previous => previous && ({ ...previous, ...change })); setDirty(true); setFeedback(null); };
  const patchRule = (rule: WatchdogRuleConfig, field: keyof WatchdogRuleConfig, value: number | string | boolean) => patch({ rules: { ...draft.rules, [rule.id]: { ...rule, [field]: value } } });
  const persist = async (policy: WatchdogPolicy, auditReason: string, expectedVersion: number) => {
    setBusy(true); setFeedback(null);
    try {
      const result = await api.saveWatchdog(policy, auditReason, expectedVersion);
      setDraft(clone(policy)); setVersion(result.version ?? expectedVersion + 1); setDirty(false); setReason('');
      await Promise.all([refreshAlerts(), refreshAudit()]);
      setFeedback({ ok: true, message: result.message ?? 'Policy saved and applied.' });
    } catch (error) { setFeedback({ ok: false, message: error instanceof Error ? error.message : String(error) }); }
    finally { setBusy(false); }
  };
  const quickMute = async (minutes: number) => {
    setBusy(true);
    try {
      const current = await api.watchdog();
      await persist({ ...current.policy, muted_until: minutes ? Math.floor(Date.now() / 1000) + minutes * 60 : 0 }, reason.trim() || (minutes ? `Mute Watchdog alerts for ${minutes} minutes` : 'Unmute Watchdog alerts'), current.version);
    } catch (error) { setFeedback({ ok: false, message: error instanceof Error ? error.message : String(error) }); setBusy(false); }
  };
  const test = async () => {
    setBusy(true); setFeedback(null);
    try { const result = await api.testAlert(reason.trim() || 'Operator requested a Watchdog delivery test'); await refreshAlerts(); setFeedback({ ok: true, message: result.message }); }
    catch (error) { setFeedback({ ok: false, message: error instanceof Error ? error.message : String(error) }); }
    finally { setBusy(false); }
  };
  return <div className="wd-page">
    <section className="panel" aria-labelledby="wd-routing">
      <div className="panel-header"><div><h2 id="wd-routing" className="panel-title">Delivery & routing policy</h2><p className="panel-caption">Rule changes apply when saved. Lower severity alerts remain visible here.</p></div><StatusChip tone={muted ? 'warn' : 'ok'}>{muted ? 'Muted' : 'Unmuted'}</StatusChip></div>
      <div className="panel-body">
        {alertsError.value && <p role="alert" className="control-error">Live status refresh failed: {alertsError.value}</p>}
        <div className="settings-grid">
          <label className="setting-field"><span className="setting-label">Master enabled</span><span className="toggle-row"><input type="checkbox" checked={draft.enabled} disabled={readOnly || busy} onChange={e => patch({ enabled: e.currentTarget.checked })} />{draft.enabled ? 'Enabled' : 'Disabled'}</span></label>
          <label className="setting-field"><span className="setting-label">Recipients</span><select value={selector} disabled={readOnly || busy} onChange={e => patch({ recipients: e.currentTarget.value === 'custom' ? '' : e.currentTarget.value })}><option value="all">All authorized senders + active account</option><option value="self">Active account only</option><option value="custom">Custom CSV</option></select></label>
          {selector === 'custom' && <label className="setting-field"><span className="setting-label">Custom recipient CSV</span><input value={draft.recipients} disabled={readOnly || busy} placeholder="E.164 numbers or Signal UUIDs" onInput={e => patch({ recipients: e.currentTarget.value })} /></label>}
          <label className="setting-field"><span className="setting-label">Minimum severity for Signal</span><select value={draft.notify_min_severity} disabled={readOnly || busy} onChange={e => patch({ notify_min_severity: e.currentTarget.value as Severity })}>{severities.map(severity => <option key={severity} value={severity}>{severity.toUpperCase()}</option>)}</select></label>
          <label className="setting-field"><span className="setting-label">Ignored namespaces</span><input value={draft.ignored_namespaces} disabled={readOnly || busy} onInput={e => patch({ ignored_namespaces: e.currentTarget.value })} /></label>
        </div>
        <div className="wd-quick-actions"><span>{muted ? `Muted until ${new Date(data.policy.muted_until * 1000).toLocaleString()}` : 'Signal alerts are unmuted'}</span>
          <button className="btn" disabled={readOnly || busy || dirty} onClick={() => void quickMute(60)}>Mute 1h</button><button className="btn" disabled={readOnly || busy || dirty} onClick={() => void quickMute(480)}>Mute 8h</button><button className="btn" disabled={readOnly || busy || dirty || !muted} onClick={() => void quickMute(0)}>Unmute</button>
          <button className="btn" disabled={readOnly || busy} onClick={() => void test()}>Send Test Alert</button>
        </div>
        <p className="setting-help">Quick actions use the saved policy and record an audit reason. Save or discard changes before changing mute state. Test delivery respects the saved enable and mute settings.</p>
      </div>
    </section>
    <section className="panel" aria-labelledby="wd-watchlist"><div className="panel-header"><div><h2 id="wd-watchlist" className="panel-title">Watchlist rules</h2><p className="panel-caption">{data.checks.filter(c => c.status === 'firing').length} firing · {data.checks.filter(c => c.status === 'unknown').length} unavailable · live values refresh every 15 seconds</p></div></div>
      {groups.map(group => <div className="wd-rule-group" key={group.id}><h3>{group.label}</h3><div className="wd-table-wrap"><table className="wd-rules"><thead><tr><th>Rule / enabled</th><th>Severity</th><th>Threshold</th><th>Duration (s)</th><th>Cooldown (s)</th><th>Live status / measured value</th></tr></thead><tbody>
        {Object.values(draft.rules).filter(rule => rule.category === group.id).map(rule => { const check = checks.get(rule.id); return <tr key={rule.id}>
          <td><label className="toggle-row"><input type="checkbox" checked={rule.enabled} disabled={readOnly || busy} onChange={e => patchRule(rule, 'enabled', e.currentTarget.checked)} /><strong>{rule.name}</strong></label><p className="setting-help">{rule.description}</p></td>
          <td><select aria-label={`${rule.name} severity`} value={rule.severity} disabled={readOnly || busy} onChange={e => patchRule(rule, 'severity', e.currentTarget.value)}>{severities.map(severity => <option key={severity} value={severity}>{severity.toUpperCase()}</option>)}</select></td>
          {(['threshold', 'duration_sec', 'cooldown_sec'] as const).map(field => <td key={field}><input className="wd-number" aria-label={`${rule.name} ${field}`} type="number" min="0" step={field === 'threshold' ? 'any' : '1'} value={rule[field]} disabled={readOnly || busy} onInput={e => patchRule(rule, field, Number(e.currentTarget.value))} /></td>)}
          <td><StatusChip tone={check?.status === 'firing' ? 'bad' : check?.status === 'healthy' ? (check.pending ? 'warn' : 'ok') : check?.status === 'disabled' ? 'neutral' : 'warn'}>{check?.status === 'healthy' && check.pending ? 'Pending' : check?.status ?? 'Waiting'}</StatusChip><div className="wd-measurement">{check?.measured_value == null ? '—' : Number(check.measured_value.toFixed(2)).toLocaleString()}</div><p className="setting-help">{check?.message}</p>{!!check?.last_state_change && <small>Changed {new Date(check.last_state_change * 1000).toLocaleString()}</small>}</td>
        </tr>; })}
      </tbody></table></div></div>)}
      <div className="panel-body"><h3>Recent alerts</h3>{data.alerts.length ? [...data.alerts].reverse().slice(0, 20).map(alert => <article className="wd-alert" key={alert.id}><StatusChip tone={alert.severity === 'critical' ? 'bad' : alert.severity === 'warning' ? 'warn' : 'neutral'}>{alert.severity.toUpperCase()}</StatusChip><strong>{alert.subject}</strong><time>{new Date(alert.timestamp * 1000).toLocaleString()}</time><p>{alert.message}</p>{rank(alert.severity) < rank(data.policy.notify_min_severity) && <small>UI only · below the Signal severity filter</small>}</article>) : <EmptyState text="No recent alerts." />}</div>
    </section>
    <section className="panel wd-save-bar" aria-label="Save Watchdog policy"><div><label className="setting-field"><span className="setting-label">Audit reason</span><input value={reason} minLength={4} maxLength={2000} placeholder="Why are you changing this policy? (4+ characters)" disabled={readOnly || busy} onInput={e => setReason(e.currentTarget.value)} /></label><p className="setting-help">{readOnly ? 'Read-only mode' : dirty ? 'Unsaved policy changes' : `Saved policy · version ${version}`}</p></div><div className="wd-save-buttons"><button className="btn" disabled={!dirty || busy} onClick={() => { setDirty(false); setDraft(clone(data.policy)); setVersion(data.version); setFeedback(null); }}>Discard changes</button><button className="btn primary" disabled={readOnly || busy || !dirty || reason.trim().length < 4} onClick={() => void persist(draft, reason.trim(), version)}>{busy ? 'Working…' : 'Save Watchdog Policy'}</button></div>{feedback && <p role="status" className={feedback.ok ? 'control-ok' : 'control-error'}>{feedback.message}</p>}</section>
  </div>;
}
