import { useState } from 'preact/hooks';
import { locked, paths, useResource } from '../api';
import type { Repository, SyncPolicy, Target, Vault } from '../types';
import {
  Action,
  Bar,
  Button,
  bytes,
  Card,
  Commit,
  Copy,
  DataTable,
  duration,
  Field,
  Load,
  MutationBar,
  num,
  SlideDrawer,
  stamp,
  StatStrip,
  Status,
  Toggle,
} from '../design/Primitives';

function Targets({ repo }: { repo: Repository }) {
  const [target, edit] = useState<Target>(),
    [busy, wait] = useState(false);
  const close = () => edit(undefined);
  return (
    <Card title="Backup targets">
      <DataTable
        rows={repo.targets}
        columns={[
          [
            'Target',
            (x) => (
              <>
                {x.id}
                <small>{x.tier}</small>
              </>
            ),
            (x) => x.id,
          ],
          ['Schedule', (x) => x.schedule_mode.replaceAll('_', ' '), (x) => x.schedule_mode],
          ['Node pin', (x) => x.node_pin || 'Any'],
          ['Last raw', (x) => <code>{bytes(x.last_raw_bytes)}</code>, (x) => x.last_raw_bytes ?? 0],
          ['Added', (x) => <code>{bytes(x.last_added_bytes)}</code>, (x) => x.last_added_bytes ?? 0],
          [
            'Enabled',
            (x) => (
              <Toggle
                label={x.enabled ? 'On' : 'Off'}
                value={x.enabled}
                disabled={repo.read_only}
                set={(enabled) => edit({ ...x, enabled })}
              />
            ),
          ],
          [
            'Settings',
            (x) => (
              <Button disabled={repo.read_only || locked()} onClick={() => edit(x)}>
                Edit
              </Button>
            ),
          ],
        ]}
      />
      {target && (
        <SlideDrawer title={target.name} close={close} busy={busy}>
          <Toggle
            label="Enabled"
            value={target.enabled}
            set={(enabled) => edit({ ...target, enabled })}
          />
          <Field
            label="Schedule"
            value={target.schedule_mode}
            options={['every_run', 'weekly_sunday', 'manual']}
            set={(schedule_mode) => edit({ ...target, schedule_mode })}
          />
          <Field
            label="Node pin"
            value={target.node_pin}
            placeholder="Any"
            set={(node_pin) => edit({ ...target, node_pin })}
          />
          <Commit
            onBusy={wait}
            done={close}
            change={{
              method: 'PUT',
              path: '/api/backups/targets/' + target.id,
              body: targetPayload(target),
            }}
          />
        </SlideDrawer>
      )}
    </Card>
  );
}
function targetPayload({
  id,
  name,
  tier,
  collector_type,
  schedule_mode,
  enabled,
  node_pin,
  config_json,
}: Target) {
  return {
    id,
    name,
    tier,
    collector_type,
    schedule_mode,
    enabled,
    node_pin: node_pin || '',
    config_json,
  };
}
function Snapshots({ repo }: { repo: Repository }) {
  const [filter, set] = useState('All'),
    remote = repo.remotes.find((r) => r.name === repo.settings.active_remote)?.rclone_remote;
  return (
    <Card title="Restic snapshots">
      <Field
        disabled={false}
        label="Target"
        value={filter}
        options={['All', ...new Set(repo.snapshots.map((r) => r.target_id))]}
        set={set}
      />
      <DataTable
        key={filter}
        rows={repo.snapshots.filter((x) => filter === 'All' || filter === x.target_id)}
        columns={[
          [
            'Snapshot',
            (x) => <code title={x.snapshot_id}>{x.snapshot_id.slice(0, 12)}</code>,
            (x) => x.snapshot_id,
          ],
          ['Target', (x) => x.target_id, (x) => x.target_id],
          ['Created', (x) => <code>{stamp(x.created_at)}</code>, (x) => x.created_at],
          ['Raw size', (x) => bytes(x.raw_bytes), (x) => x.raw_bytes],
          ['Verified', (x) => (x.verified ? 'Yes' : 'No')],
          [
            'Recovery',
            (x) =>
              remote && /^[A-Za-z0-9_:/-]+$/.test(remote) && /^[a-f0-9]{64}$/.test(x.snapshot_id) ? (
                <Copy
                  label="Copy restore command"
                  value={
                    "restic -r 'rclone:" +
                    remote +
                    "' restore " +
                    x.snapshot_id +
                    ' --target ./restore-' +
                    x.snapshot_id.slice(0, 8)
                  }
                />
              ) : (
                'Unavailable'
              ),
          ],
        ]}
      />
    </Card>
  );
}
function Operations({ repo: r }: { repo: Repository }) {
  const running = r.runs.some((x) => x.status === 'running');
  return (
    <>
      <StatStrip
        items={[
          ['Repository', bytes(r.footprint_bytes), r.settings.active_remote],
          [
            'Enabled targets',
            r.targets.filter((x) => x.enabled).length,
            r.targets.length + ' registered',
          ],
          ['Snapshots', r.snapshots.length, 'Deep check · ' + stamp(r.last_deep_verification)],
          ['Next run', stamp(r.next_scheduled_run), 'Africa/Tripoli'],
        ]}
      />
      <div class="row">
        {[
          ['Run Full Backup', 'full'],
          ['Run Critical', 'critical_only'],
          ['Verify Repository', 'verify_only'],
        ].map(([label, mode]) => (
          <Action
            label={label}
            primary={mode === 'full'}
            disabled={running || r.read_only}
            change={{ path: '/api/backups/run', body: { mode, target_ids: [] } }}
          >
            Queue {mode.replaceAll('_', ' ')} on {r.settings.active_remote}?
          </Action>
        ))}
      </div>
      <Card title="Run History">
        <DataTable
          rows={r.runs}
          size={6}
          details={(x) => (
            <>
              {x.run_id} {x.error_message}
            </>
          )}
          columns={[
            ['Start', (x) => <code>{stamp(x.started_at)}</code>, (x) => x.started_at],
            ['Mode', (x) => x.mode.replaceAll('_', ' '), (x) => x.mode],
            ['Result', (x) => <Status value={x.status} />, (x) => x.status],
            ['Duration', (x) => <code>{duration(x.duration_ms)}</code>, (x) => x.duration_ms],
            ['Added', (x) => <code>{bytes(x.added_bytes)}</code>, (x) => x.added_bytes],
          ]}
        />
      </Card>
    </>
  );
}
export function Backups({ tab }: { tab: string }) {
  return (
    <Load from={useResource<Repository>(paths.backup, tab === 'operations' ? 20000 : 0)}>
      {(repo) =>
        tab === 'targets' ? (
          <Targets repo={repo} />
        ) : tab === 'snapshots' ? (
          <Snapshots repo={repo} />
        ) : (
          <Operations repo={repo} />
        )
      }
    </Load>
  );
}

function Policy({ policy }: { policy: SyncPolicy }) {
  const [draft, edit] = useState<SyncPolicy>(),
    p = draft || policy;
  const field = (key: keyof SyncPolicy) => (value: string) =>
    edit({ ...p, [key]: typeof p[key] === 'number' ? Number(value) : value });
  return (
    <>
      <Card title="Sync policy">
        <div class="fields">
          <Toggle
            label="Sync Enabled"
            value={p.sync_enabled}
            set={(sync_enabled) => edit({ ...p, sync_enabled })}
          />
          <Field label="Timezone" value={p.timezone} set={field('timezone')} />
          <Field label="Window Start" type="time" value={p.window_start} set={field('window_start')} />
          <Field label="Window End" type="time" value={p.window_end} set={field('window_end')} />
          <Field
            label="Bandwidth Limit KiB/s"
            type="number"
            min={1}
            max={1000000}
            value={p.bwlimit_kbps}
            set={field('bwlimit_kbps')}
          />
          <Field
            label="Hot-Cache Cap GiB"
            type="number"
            min={0}
            max={40}
            value={p.hot_cache_cap_gb}
            set={field('hot_cache_cap_gb')}
          />
        </div>
      </Card>
      {draft && (
        <MutationBar
          discard={() => edit(undefined)}
          change={{ path: paths.vault + '/policy', method: 'PUT', body: p }}
        />
      )}
    </>
  );
}
function VaultStatus({ v }: { v: Vault }) {
  const p = v.policy,
    q = v.last_verify_summary;
  const action = (action: string) => ({ path: paths.vault + '/actions', body: { action } });
  return (
    <>
      <StatStrip
        items={[
          [
            'Cloud Status',
            v.cloud_connected ? 'Connected' : 'Offline',
            v.last_sync_status || 'No sync recorded',
          ],
          [
            'Night Window',
            p.window_start + '–' + p.window_end,
            p.sync_enabled ? p.timezone : 'Sync disabled',
          ],
          [
            'Staged Queue',
            bytes(v.staged_bytes),
            v.staged + ' staged · ' + v.syncing + ' syncing · ' + v.errors + ' errors',
          ],
          ['Hot-Cache & PVC', bytes(v.hot_bytes), bytes(v.pvc_free_bytes) + ' free'],
        ]}
      />
      <Card
        title="Cloud Integrity"
        action={<Status value={v.verify_running ? 'Running' : v.last_verify_status} />}
      >
        <Bar label="Volume used" value={v.pvc_used_pct} />
        <code>
          {stamp(v.last_verify_at)} · {num(q?.checked_items)} checked · {bytes(q?.checked_bytes)} ·{' '}
          {num(q?.missing_items)} missing · {num(q?.corrupt_items)} corrupt
        </code>
        {v.last_sync_error && <p>{v.last_sync_error}</p>}
        <div class="row">
          <Action
            primary
            label="Verify Cloud Integrity"
            disabled={!v.cloud_connected || v.verify_running}
            change={{ path: paths.vault + '/verify' }}
          />
          {['Test Remote', 'Sync Now', 'Evict Hot-Cache'].map((label, i) => (
            <Action
              label={label}
              disabled={!v.cloud_connected}
              change={action(['test_remote', 'sync_now', 'evict_cache'][i])}
            />
          ))}
        </div>
      </Card>
      <div class="row spread">
        <a href="#/connectors/storage">Cloud remote settings →</a>
        {v.cloud_connected ? (
          <Action danger label="Disconnect" change={action('disconnect')}>
            Pause cloud access for Cassetto. The saved connection can be resumed later.
          </Action>
        ) : (
          v.has_saved_remote && (
            <Action
              label="Reconnect"
              change={{ path: paths.vault + '/connect', body: { mode: 'resume' } }}
            />
          )
        )}
      </div>
    </>
  );
}
export function Cassetto({ tab }: { tab: string }) {
  return (
    <Load from={useResource<Vault>(paths.vault + '/status', tab === 'status' ? 20000 : 0)}>
      {(v) =>
        !v.reachable ? (
          <p>Cassetto unavailable</p>
        ) : tab === 'policy' ? (
          <Policy policy={v.policy} />
        ) : (
          <VaultStatus v={v} />
        )
      }
    </Load>
  );
}
