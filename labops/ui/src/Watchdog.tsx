import { useEffect, useState } from 'preact/hooks';
import { api, auditReasonLength } from './api';
import { alertsError, refreshAlerts, refreshAudit, watchdogState } from './store';
import { EmptyState } from './Shared';
import type { AlarmSeverity, RuleCondition, Severity, WatchdogPolicy, WatchdogRuleConfig, WatchdogCheck, KnownDevice, DeviceClient } from './types';

const tiers: Severity[] = ['info', 'minor', 'major', 'critical', 'cleared'];
const alarmTiers: AlarmSeverity[] = ['info', 'minor', 'major', 'critical'];
const groups = [{ id: 'cudy', label: 'Cudy Router' }, { id: 'sensors', label: 'Environmental Sensors' }, { id: 'pipeline', label: 'Data Pipeline' }, { id: 'cluster', label: 'Nodes & Cluster' }, { id: 'cassetto', label: 'Cassetto' }];
const clone = (p: WatchdogPolicy): WatchdogPolicy => ({ ...p, known_devices: Object.fromEntries(Object.entries(p.known_devices).map(([mac, device]) => [mac, { ...device }])), notify_severities: { ...p.notify_severities }, rules: Object.fromEntries(Object.entries(p.rules).map(([id, r]) => [id, { ...r, conditions: r.conditions.map(c => ({ ...c })) }])) });
function duration(seconds: number) {
  const sec = Math.max(0, Math.floor(seconds));
  if (sec >= 86400) return `${Math.floor(sec / 86400)}d ${Math.floor(sec % 86400 / 3600)}h`;
  if (sec >= 3600) return `${Math.floor(sec / 3600)}h ${Math.floor(sec % 3600 / 60)}m`;
  if (sec >= 60) return `${Math.floor(sec / 60)}m ${sec % 60}s`;
  return `${sec}s`;
}

function clientRate(mbps: number | null) {
  if (mbps == null) return 'Throughput unavailable';
  if (mbps === 0) return 'Idle';
  return mbps < 1 ? `${Math.round(mbps * 1000)} kbps` : `${mbps.toFixed(2)} Mbps`;
}
const title = (text: string) => text.charAt(0).toUpperCase() + text.slice(1);
function Badge({ state }: { state: string }) { return <span className={`wd-badge wd-${state.toLowerCase()}`}>{title(state)}</span>; }
function conditionText(c: RuleCondition, r: WatchdogRuleConfig) {
  if (r.kind === 'boolean') return c.label;
  if (r.id === 'cudy_band_ca') return `Band != ${c.threshold} or CA dropped`;
  if (c.op === 'stalled') return `0 MB/h for ${duration(c.duration_sec ?? 10800)}`;
  if (c.op === 'pace_low') return `< ${c.threshold}% after cycle day 22`;
  return `${c.op} ${c.threshold} ${r.unit}`;
}
function RuleCard({ rule, check, disabled, update }: { rule: WatchdogRuleConfig; check?: WatchdogCheck; disabled: boolean; update: (rule: WatchdogRuleConfig) => void }) {
  const patch = (field: string, value: unknown) => update({ ...rule, [field]: value });
  const patchCondition = (index: number, field: string, value: unknown) => patch('conditions', rule.conditions.map((c, i) => i === index ? { ...c, [field]: value } : c));
  const status = check?.status === 'disabled' ? 'off' : check?.status === 'unavailable' || !check ? 'unavailable' : check.status === 'firing' ? check.severity : 'healthy';
  const showActivity = check?.status === 'firing' || (check?.duration_sec ?? 0) > 0 || (check?.flaps_24h ?? 0) > 0;
  const active = new Set(check?.readings.flatMap(reading => reading.active_conditions) ?? []);
  return <details className={`wd-card ${rule.enabled ? '' : 'wd-card-off'}`}>
    <summary className="wd-card-summary">
      <label className="wd-rule-toggle" onClick={e => e.stopPropagation()}><input aria-label={`Enable ${rule.name}`} type="checkbox" checked={rule.enabled} disabled={disabled} onChange={e => patch('enabled', e.currentTarget.checked)} /></label>
      <div className="wd-rule-heading"><strong>{rule.name}</strong><p>{rule.description}</p><div className="wd-condition-pills">{rule.conditions.filter(c => c.enabled).map(c => <span key={c.id} className={`wd-condition-pill ${active.has(c.id) ? `wd-active wd-${c.severity}` : ''}`}>{title(c.severity)} {conditionText(c, rule)}</span>)}</div></div>
      <div className="wd-live-readings">{check?.readings.length ? check.readings.map(reading => <div key={reading.entity} className="wd-live-reading"><strong>{reading.display_value}</strong><small>{reading.entity} · {reading.status === 'firing' ? title(reading.severity) : title(reading.status)}{reading.pending ? ' · hold pending' : ''}</small>{reading.trend && <small>{reading.trend}</small>}</div>) : <strong>{check?.display_value || 'Waiting for telemetry'}</strong>}</div>
      <div className="wd-rule-state"><Badge state={status} />{check?.pending && <small>Hold pending</small>}{showActivity && <><small>{duration(check?.duration_sec ?? 0)} active</small><small>{check?.flaps_24h ?? 0} flaps / 24h</small></>}<span className="wd-expand-hint">Edit / details ▾</span></div>
    </summary>
    <div className="wd-rule-editor">
      <div className="wd-editor-title"><h4>Alarm conditions</h4>{rule.kind !== 'boolean' && rule.id !== 'cudy_band_ca' && <button className="btn" disabled={disabled || rule.conditions.length >= 20} onClick={() => patch('conditions', [...rule.conditions, { id: `condition_${Date.now()}_${rule.conditions.length}`, enabled: true, severity: 'minor', op: '>', threshold: 0, label: 'New condition' }])}>Add condition</button>}</div>
      {rule.conditions.map((c, index) => <div className="wd-condition-editor" key={c.id}>
        <label className="wd-condition-enable"><input aria-label={`Enable ${c.label}`} type="checkbox" checked={c.enabled} disabled={disabled} onChange={e => patchCondition(index, 'enabled', e.currentTarget.checked)} />Enabled</label>
        <label className="setting-field"><span>Label</span><input value={c.label} disabled={disabled} onInput={e => patchCondition(index, 'label', e.currentTarget.value)} /></label>
        <label className="setting-field"><span>Severity</span><select value={c.severity} disabled={disabled} onChange={e => patchCondition(index, 'severity', e.currentTarget.value)}>{alarmTiers.map(t => <option key={t} value={t}>{title(t)}</option>)}</select></label>
        {rule.kind !== 'boolean' && <>
          <label className="setting-field"><span>Operator</span><select value={c.op} disabled={disabled} onChange={e => { const op = e.currentTarget.value; patch('conditions', rule.conditions.map((item, i) => i === index ? { ...item, op, threshold: op === 'stalled' ? 0 : item.threshold, duration_sec: op === 'stalled' ? item.duration_sec || 10800 : 0 } : item)); }}>{rule.id === 'cudy_band_ca' ? <option value="bool">Different band / CA dropped</option> : <><option value=">">Greater than (&gt;)</option><option value="<">Less than (&lt;)</option>{rule.id === 'cudy_quota' && <><option value="stalled">Stalled counter</option><option value="pace_low">Low cycle pace</option></>}</>}</select></label>
          {c.op !== 'stalled' && <label className="setting-field"><span>{rule.id === 'cudy_band_ca' ? 'Target band' : 'Threshold'} <small>{rule.unit === 'sec' ? `s (${duration(c.threshold)})` : rule.unit}</small></span><input type="number" step="any" value={c.threshold} disabled={disabled} onInput={e => patchCondition(index, 'threshold', Number(e.currentTarget.value))} /></label>}
          {c.op === 'stalled' && <label className="setting-field"><span>Stalled hold (s) <small>({duration(c.duration_sec ?? 10800)})</small></span><input type="number" min="0" step="1" value={c.duration_sec ?? 10800} disabled={disabled} onInput={e => patchCondition(index, 'duration_sec', Number(e.currentTarget.value))} /></label>}
        </>}
        {rule.conditions.length > 1 && <button className="btn" aria-label={`Remove ${c.label}`} disabled={disabled} onClick={() => patch('conditions', rule.conditions.filter((_, i) => i !== index))}>Remove</button>}
      </div>)}
      <div className="settings-grid wd-rule-timing">
        <label className="setting-field"><span>Hysteresis clear margin ({rule.unit || 'boolean'}) {rule.unit === 'sec' && <small>({duration(rule.hysteresis)})</small>}</span>{rule.kind === 'boolean' ? <span className="setting-help">Recovery starts when the fault clears</span> : <input type="number" min="0" step="any" value={rule.hysteresis} disabled={disabled} onInput={e => patch('hysteresis', Number(e.currentTarget.value))} />}</label>
        {([
          ['duration_sec', 'Hold duration', rule.duration_sec],
          ['recovery_sec', 'Recovery hold', rule.recovery_sec || 60],
          ['cooldown_sec', 'Cooldown', rule.cooldown_sec],
        ] as const).map(([field, label, seconds]) => <label className="setting-field" key={field}>
          <span>{label} (s) <small>({duration(seconds)})</small></span>
          <input type="number" min={field === 'cooldown_sec' && rule.category === 'cassetto' ? 21600 : field === 'recovery_sec' ? 1 : 0} step="1" value={seconds} disabled={disabled} onInput={e => patch(field, Number(e.currentTarget.value))} />
        </label>)}
      </div>
      <div className="wd-diagnostics"><div><strong>Probable cause</strong><p>{check?.probable_cause || 'No current diagnostic evidence.'}</p></div>{check?.trend && <div><strong>Trend</strong><p>{check.trend}</p></div>}<label className="setting-field"><span>Suggested action</span><textarea rows={2} value={rule.suggested_action} disabled={disabled} onInput={e => patch('suggested_action', e.currentTarget.value)} /></label></div>
    </div>
  </details>;
}
function TrustedDevices({ devices, clients, error, disabled, update }: { devices: Record<string, KnownDevice>; clients: DeviceClient[]; error: string; disabled: boolean; update: (devices: Record<string, KnownDevice>) => void }) {
  const [mac, setMAC] = useState('');
  const [name, setName] = useState('');
  const [validation, setValidation] = useState('');
  const patch = (key: string, change: Partial<KnownDevice>) => update({ ...devices, [key]: { ...devices[key], ...change } });
  const trust = (client: DeviceClient) => update({ ...devices, [client.mac]: { mac: client.mac, name: client.friendly_name || client.hostname || client.mac, watch_presence: false, added_at: Math.floor(Date.now() / 1000) } });
  const add = () => {
    const normalized = mac.trim().replace(/-/g, ':').toUpperCase();
    if (!/^([0-9A-F]{2}:){5}[0-9A-F]{2}$/.test(normalized)) { setValidation('Enter a MAC address such as AA:BB:CC:DD:EE:FF.'); return; }
    if (!name.trim()) { setValidation('Enter a friendly device name.'); return; }
    const existing = devices[normalized];
    update({ ...devices, [normalized]: { mac: normalized, name: name.trim(), watch_presence: existing?.watch_presence ?? false, added_at: existing?.added_at ?? Math.floor(Date.now() / 1000) } });
    setMAC(''); setName(''); setValidation('');
  };
  return <section className="panel"><div className="panel-header"><div><h2 className="panel-title">Trusted network devices</h2><p className="panel-caption">Trust recognizes a MAC for alerts. Registry changes and presence watches apply after saving with an audit reason.</p></div><small>{Object.keys(devices).length} saved / draft</small></div><div className="panel-body">
    <h3>Currently connected</h3>
    {error ? <p className="control-error" role="status">Client snapshot unavailable: {error}</p> : clients.length ? <div className="wd-device-list">{clients.map(client => { const known = devices[client.mac]; return <article className="wd-device" key={client.mac}><div><strong>{known?.name || client.hostname || client.mac}</strong><small>{client.ip || 'IP unavailable'} · {client.mac}</small><small>{clientRate(client.mbps)}{client.randomized_mac && ' · [Randomized MAC]'}</small>{client.connection_label && <span className="wd-badge">{client.connection_label}</span>}</div><div className="wd-device-actions">{known ? <><Badge state="trusted" /><label><input type="checkbox" checked={known.watch_presence} disabled={disabled} onChange={e => patch(client.mac, { watch_presence: e.currentTarget.checked })} />Watch join/leave</label></> : <><Badge state="unknown" /><button className="btn" disabled={disabled || Object.keys(devices).length >= 256} onClick={() => trust(client)}>Trust</button></>}</div></article>; })}</div> : <EmptyState text="No connected clients in the latest snapshot." />}
    <h3>Saved trusted devices</h3><div className="wd-device-list">{Object.entries(devices).sort(([a], [b]) => a.localeCompare(b)).map(([key, device]) => <div className="wd-device wd-saved-device" key={key}><label className="setting-field"><span>{key}</span><input aria-label={`Friendly name for ${key}`} value={device.name} maxLength={120} disabled={disabled} onInput={e => patch(key, { name: e.currentTarget.value })} /></label><label className="wd-condition-enable"><input type="checkbox" checked={device.watch_presence} disabled={disabled} onChange={e => patch(key, { watch_presence: e.currentTarget.checked })} />Watch presence</label><button className="btn" disabled={disabled} onClick={() => { const next = { ...devices }; delete next[key]; update(next); }}>Remove</button></div>)}</div>
    <div className="wd-device-add"><label className="setting-field"><span>MAC address</span><input value={mac} disabled={disabled} placeholder="AA:BB:CC:DD:EE:FF" onInput={e => setMAC(e.currentTarget.value)} /></label><label className="setting-field"><span>Friendly name</span><input value={name} maxLength={120} disabled={disabled} onInput={e => setName(e.currentTarget.value)} /></label><button className="btn" disabled={disabled || Object.keys(devices).length >= 256} onClick={add}>Add trusted device</button></div>{validation && <p className="control-error" role="alert">{validation}</p>}
  </div></section>;
}
export function WatchdogPage() {
  const data = watchdogState.value;
  const [draft, setDraft] = useState<WatchdogPolicy | null>(data ? clone(data.policy) : null);
  const [version, setVersion] = useState(data?.version ?? 0);
  const [isDirty, setDirty] = useState(false);
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useState<{ ok: boolean; message: string } | null>(null);
  useEffect(() => { if (data && !isDirty) { setDraft(clone(data.policy)); setVersion(data.version); } }, [data?.version, data?.policy]);
  if (!data || !draft) return <EmptyState text={alertsError.value ? `Watchdog unavailable: ${alertsError.value}` : 'Loading Watchdog…'} />;
  const readOnly = data.readOnly;
  const disabled = readOnly || busy;
  const checks = new Map(data.checks.map(c => [c.rule_id, c]));
  const muted = data.policy.muted_until > Date.now() / 1000;
  const selector = ['all', 'self'].includes(draft.recipients) ? draft.recipients : 'custom';
  const patch = (change: Partial<WatchdogPolicy>) => { setDraft(p => p && ({ ...p, ...change })); setDirty(true); setFeedback(null); };
  const persist = async (policy: WatchdogPolicy, auditReason: string, expectedVersion: number) => {
    setBusy(true); setFeedback(null);
    try { const result = await api.saveWatchdog(policy, auditReason, expectedVersion); setDraft(clone(policy)); setVersion(result.version ?? expectedVersion + 1); setDirty(false); setReason(''); await Promise.all([refreshAlerts(), refreshAudit()]); setFeedback({ ok: true, message: result.message ?? 'Watchdog policy saved and applied.' }); }
    catch (e) { setFeedback({ ok: false, message: e instanceof Error ? e.message : String(e) }); } finally { setBusy(false); }
  };
  const mute = async (minutes: number) => {
    setBusy(true); try { const current = await api.watchdog(); await persist({ ...current.policy, muted_until: minutes ? Math.floor(Date.now() / 1000) + minutes * 60 : 0 }, minutes ? `Mute Watchdog for ${minutes} minutes` : 'Unmute Watchdog delivery', current.version); }
    catch (e) { setFeedback({ ok: false, message: String(e) }); setBusy(false); }
  };
  const test = async () => { setBusy(true); try { const result = await api.testAlert('Operator requested a Watchdog delivery test'); await refreshAlerts(); setFeedback({ ok: true, message: result.message }); } catch (e) { setFeedback({ ok: false, message: String(e) }); } finally { setBusy(false); } };
  return <div className={`wd-page ${isDirty ? 'wd-page-dirty' : ''}`}>
    <section className="panel"><div className="panel-header"><div><h2 className="panel-title">Routing & delivery</h2><p className="panel-caption">Alarms escalate in place. Each Signal notification tier is independent.</p></div><Badge state={muted ? 'muted' : 'healthy'} /></div><div className="panel-body">
      {alertsError.value && <p className="control-error" role="alert">Live refresh failed: {alertsError.value}</p>}
      <div className="settings-grid">
        <label className="setting-field"><span>Master enabled</span><span className="toggle-row"><input type="checkbox" checked={draft.enabled} disabled={disabled} onChange={e => patch({ enabled: e.currentTarget.checked })} />{draft.enabled ? 'Enabled' : 'Disabled'}</span></label>
        <label className="setting-field"><span>Recipients</span><select value={selector} disabled={disabled} onChange={e => patch({ recipients: e.currentTarget.value === 'custom' ? '' : e.currentTarget.value })}><option value="all">All authorized senders + active account</option><option value="self">Active account only</option><option value="custom">Custom CSV</option></select></label>
        {selector === 'custom' && <label className="setting-field"><span>Recipient CSV</span><input value={draft.recipients} disabled={disabled} placeholder="E.164 numbers or Signal UUIDs" onInput={e => patch({ recipients: e.currentTarget.value })} /></label>}
        <label className="setting-field"><span>Ignored namespaces</span><input value={draft.ignored_namespaces} disabled={disabled} onInput={e => patch({ ignored_namespaces: e.currentTarget.value })} /></label>
      </div>
      <fieldset className="wd-delivery-tiers"><legend>Signal notification tiers</legend>{tiers.map(tier => <label key={tier}><input type="checkbox" checked={draft.notify_severities[tier]} disabled={disabled} onChange={e => patch({ notify_severities: { ...draft.notify_severities, [tier]: e.currentTarget.checked } })} /><Badge state={tier} /></label>)}</fieldset>
      <div className="wd-quick-actions"><span>{muted ? `Muted until ${new Date(data.policy.muted_until * 1000).toLocaleString()}` : 'Delivery unmuted'}</span><button className="btn" disabled={disabled || isDirty} onClick={() => void mute(60)}>Mute 1h</button><button className="btn" disabled={disabled || isDirty} onClick={() => void mute(480)}>Mute 8h</button><button className="btn" disabled={disabled || isDirty || !muted} onClick={() => void mute(0)}>Unmute</button><button className="btn" disabled={disabled} onClick={() => void test()}>Send Test Alert</button></div>
      <p className="setting-help">Quick actions are audited and use the saved policy. Test alerts respect saved enable, mute and Critical delivery settings.</p>
      {isDirty && <button className="btn-link" type="button" onClick={() => {
        const save = document.getElementById('watchdog-save');
        save?.focus({ preventScroll: true });
        const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        save?.scrollIntoView({ behavior: reduceMotion ? 'auto' : 'smooth' });
      }}>Review unsaved changes</button>}
      {feedback && <p role="status" className={feedback.ok ? 'control-ok' : 'control-error'}>{feedback.message}</p>}
    </div></section>
    <TrustedDevices devices={draft.known_devices} clients={data.clients ?? []} error={data.clients_error} disabled={disabled} update={known_devices => patch({ known_devices })} />
    {groups.map(group => <section className="wd-category" key={group.id}><div className="wd-category-heading"><h2>{group.label}</h2><small>{Object.values(draft.rules).filter(r => r.category === group.id).length} rules</small></div>{Object.values(draft.rules).filter(r => r.category === group.id).map(rule => <RuleCard key={rule.id} rule={rule} check={checks.get(rule.id)} disabled={disabled} update={r => patch({ rules: { ...draft.rules, [r.id]: r } })} />)}</section>)}
    {isDirty && <section className="panel wd-save-bar" id="watchdog-save" tabIndex={-1} aria-label="Save Watchdog policy"><label className="setting-field"><span>Audit reason</span><input value={reason} minLength={4} maxLength={2000} placeholder="Why are you changing this policy? (4+ characters)" disabled={disabled} onInput={e => setReason(e.currentTarget.value)} /></label><div className="wd-save-buttons"><button className="btn" disabled={busy} onClick={() => { setDraft(clone(data.policy)); setVersion(data.version); setDirty(false); setReason(''); }}>Discard</button><button className="btn primary" disabled={disabled || auditReasonLength(reason) < 4} onClick={() => void persist(draft, reason.trim(), version)}>{busy ? 'Saving…' : 'Save Watchdog Policy'}</button></div></section>}
    <section className="panel"><div className="panel-header"><h2 className="panel-title">Recent alarm transitions</h2><small>{data.checks.filter(c => c.status === 'firing').length} firing · {data.checks.filter(c => c.status === 'unavailable').length} unavailable</small></div><div className="panel-body">{data.alerts.length ? [...data.alerts].reverse().slice(0, 30).map(a => <article className="wd-alert" key={a.id}><Badge state={a.severity} /><strong>{a.rule_name || a.subject}</strong><time>{new Date(a.timestamp * 1000).toLocaleString()}</time><p>{a.summary || a.message}</p><small>{duration(a.duration_sec)} duration · {a.flaps_24h} flaps / 24h{!data.policy.notify_severities[a.severity] ? ' · UI only' : ''}</small><dl><dt>Probable cause</dt><dd>{a.probable_cause}</dd>{a.trend && <><dt>Trend</dt><dd>{a.trend}</dd></>}<dt>Suggested action</dt><dd>{a.suggested_action}</dd></dl></article>) : <EmptyState text="No recent alarm transitions." />}</div></section>
  </div>;
}
