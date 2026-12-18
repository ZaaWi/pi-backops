import { useState } from 'preact/hooks';
import { locked, paths, useResource } from '../api';
import type { Policy, Rule, Summary, Watch } from '../types';
import {
  Action,
  Button,
  Card,
  Commit,
  DataTable,
  Field,
  Filters,
  Load,
  MutationBar,
  SlideDrawer,
  stamp,
  Status,
  Toggle,
} from '../design/Primitives';
import { Alarms } from './Compute';

function Incidents({ watch: w }: { watch: Watch }) {
  const summary = useResource<Summary>(paths.summary, 15000),
    muted = w.policy.muted_until > Date.now() / 1000;
  return (
    <>
      <Card
        title="Firing alarms"
        action={
          <small>
            {muted ? 'Muted until ' + stamp(w.policy.muted_until) : 'Notifications unmuted'}
          </small>
        }
      >
        <div class="row">
          {[60, 480, 0].map((minutes) => (
            <Action
              disabled={w.readOnly || (!minutes && !muted)}
              label={minutes ? 'Mute ' + minutes / 60 + 'h' : 'Unmute'}
              change={{ path: paths.alerts + '/mute', body: { minutes } }}
            />
          ))}
          <Action
            primary
            label="Send Test Alert"
            disabled={w.readOnly}
            change={{ path: paths.alerts + '/test' }}
          >
            Delivery respects saved Signal tiers and mute policy.
          </Action>
        </div>
        <Load from={summary}>{(s) => <Alarms summary={s} />}</Load>
      </Card>
      <Card title="Recent Alarm Transitions">
        <div>
          {[...w.alerts]
            .sort((a, b) => b.timestamp - a.timestamp)
            .slice(0, 5)
            .map((a) => (
              <div class="row line">
                <code>{stamp(a.timestamp)}</code>
                <Status value={a.severity} />
                <span class="grow">{a.summary || a.rule_name}</span>
              </div>
            ))}
          {!w.alerts.length && <p>No recent transitions</p>}
        </div>
      </Card>
    </>
  );
}
const policyChange = (w: Watch, policy: Policy) => ({
  method: 'PUT' as const,
  path: paths.watch + '/policy',
  body: { version: w.version, policy },
});
function RuleEditor({
  watch: w,
  initial,
  close,
}: {
  watch: Watch;
  initial: Rule;
  close: () => void;
}) {
  const [r, set] = useState(initial),
    [busy, wait] = useState(false);
  return (
    <SlideDrawer title={r.name} close={close} busy={busy}>
      <p>{r.description}</p>
      <Toggle label="Rule enabled" value={r.enabled} set={(enabled) => set({ ...r, enabled })} />
      {r.conditions.map((c, i) => {
        function patch(delta: Partial<typeof c>) {
          set({ ...r, conditions: r.conditions.map((v, n) => (i === n ? { ...v, ...delta } : v)) });
        }
        return (
          <div class="line stack">
            <Toggle label={c.label} value={c.enabled} set={(enabled) => patch({ enabled })} />
            <div class="fields">
              <Field
                label="Severity"
                options={['info', 'minor', 'major', 'critical']}
                value={c.severity}
                set={(severity) => patch({ severity })}
              />
              {c.op === 'stalled' ? (
                <Field
                  label="Hold (s)"
                  type="number"
                  value={c.duration_sec}
                  set={(v) => patch({ duration_sec: Number(v) })}
                />
              ) : (
                r.kind !== 'boolean' && (
                  <Field
                    type="number"
                    step="any"
                    label={'Threshold ' + c.op + ' ' + r.unit}
                    value={c.threshold}
                    set={(v) => patch({ threshold: Number(v) })}
                  />
                )
              )}
            </div>
          </div>
        );
      })}
      <div class="fields">
        <Field
          label="Duration (s)"
          type="number"
          min={0}
          value={r.duration_sec}
          set={(v) => set({ ...r, duration_sec: Number(v) })}
        />
        <Field
          label="Cooldown (s)"
          min={r.category === 'cassetto' ? 21600 : 0}
          type="number"
          value={r.cooldown_sec}
          set={(v) => set({ ...r, cooldown_sec: Number(v) })}
        />
      </div>
      <Commit
        onBusy={wait}
        label="Save Watchdog Policy"
        done={close}
        change={policyChange(w, { ...w.policy, rules: { ...w.policy.rules, [r.id]: r } })}
      />
    </SlideDrawer>
  );
}
function Rules({ watch: w }: { watch: Watch }) {
  const [category, set] = useState('All'),
    [draft, edit] = useState<{ watch: Watch; initial: Rule }>();
  const categories: Record<string, string> = {
    cudy: 'Router',
    sensors: 'Sensors',
    pipeline: 'Pipeline',
    cluster: 'Cluster',
    cassetto: 'Cassetto',
  };
  const rows = Object.values(w.policy.rules).filter(
    (r) => category === 'All' || categories[r.category] === category,
  );
  return (
    <Card title="Monitoring rules">
      <Filters values={['All', ...Object.values(categories)]} selected={category} onSelect={set} />
      <DataTable
        key={category}
        rows={rows}
        columns={[
          [
            'Rule',
            (r) => (
              <>
                {r.name}
                <small>{categories[r.category]}</small>
              </>
            ),
            (r) => r.name,
          ],
          [
            'Reading',
            (r) => {
              const c = w.checks.find((c) => c.rule_id === r.id);
              return (
                <code>
                  {c?.display_value || c?.readings?.[0]?.display_value || c?.status || '—'}
                </code>
              );
            },
          ],
          [
            'Thresholds',
            (r) => (
              <div class="row">
                {r.conditions
                  .filter((c) => c.enabled)
                  .map((c) => (
                    <span title={c.label}>
                      <Status value={c.severity} />{' '}
                      {r.kind === 'numeric' && (
                        <code>
                          {c.op === 'bool' ? '' : c.op} {c.threshold}
                          {r.unit}
                        </code>
                      )}
                    </span>
                  ))}
              </div>
            ),
          ],
          [
            'Enabled',
            (r) => (
              <Toggle
                label={r.enabled ? 'On' : 'Off'}
                disabled={w.readOnly}
                value={r.enabled}
                set={(enabled) => edit({ watch: w, initial: { ...r, enabled } })}
              />
            ),
          ],
          [
            'Settings',
            (r) => (
              <Button
                disabled={locked() || w.readOnly}
                onClick={() => edit({ watch: w, initial: r })}
              >
                Edit
              </Button>
            ),
          ],
        ]}
      />
      {draft && <RuleEditor {...draft} close={() => edit(undefined)} />}
    </Card>
  );
}
function Delivery({ watch: w }: { watch: Watch }) {
  const [draft, edit] = useState<Watch>(),
    current = draft || w,
    p = current.policy;
  const update = (v: Partial<Policy>) => edit({ ...current, policy: { ...p, ...v } });
  return (
    <>
      <Card title="Signal notification tiers">
        <label>
          Recipients for Watchdog and AI tasks
          <select
            disabled={w.readOnly || locked()}
            value={p.recipients}
            onChange={(e) => update({ recipients: e.currentTarget.value })}
          >
            {!['all', 'authorized', 'self'].includes(p.recipients) && (
              <option value={p.recipients}>Custom recipients</option>
            )}
            <option value="all">All · account and authorized senders</option>
            <option value="authorized">Authorized senders only</option>
            <option value="self">Note to Self only</option>
          </select>
        </label>
        <Toggle
          label="Watchdog enabled"
          disabled={w.readOnly}
          value={p.enabled}
          set={(enabled) => update({ enabled })}
        />
        <div class="row">
          {['info', 'minor', 'major', 'critical', 'cleared'].map((t) => (
            <Toggle
              label={t.toUpperCase()}
              disabled={w.readOnly}
              value={p.notify_severities[t]}
              set={(value) => update({ notify_severities: { ...p.notify_severities, [t]: value } })}
            />
          ))}
        </div>
        <Field
          label="Ignored namespaces"
          disabled={locked() || w.readOnly}
          help="Comma-separated Kubernetes namespaces"
          value={p.ignored_namespaces}
          set={(ignored_namespaces) => update({ ignored_namespaces })}
        />
      </Card>
      {draft && <MutationBar discard={() => edit(undefined)} change={policyChange(current, p)} />}
    </>
  );
}
export function Watchdog({ tab }: { tab: string }) {
  return (
    <Load from={useResource<Watch>(paths.watch, 20000)}>
      {(watch) =>
        tab === 'rules' ? (
          <Rules watch={watch} />
        ) : tab === 'delivery' ? (
          <Delivery watch={watch} />
        ) : (
          <Incidents watch={watch} />
        )
      }
    </Load>
  );
}
