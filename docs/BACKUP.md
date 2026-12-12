# Backup operations

## Architecture and schema

Open **Backups** at `#/backups`. LabOps embeds and runs
[`schema.sql`](../labops/database/backup-schema.yaml) in `appdb` at startup.
The migration serializes concurrent starts and seeds targets only when the table
is empty. The existing `audit_log` receives changes in the same transaction as
the policy update or queue insertion.

| Relation | Purpose |
| --- | --- |
| `backup_settings` | Singleton schedule, time zone, window, bandwidth, disk margin, delta, verification, retention and Job limits |
| `backup_remotes` | Named rclone destinations, probe results and repository size |
| `backup_sources` | Administrator-approved collector and mount combinations |
| `backup_targets` | Enabled state, tier, schedule mode, pin, source and latest result |
| `backup_runs`, `backup_tasks` | Run totals, ordered Job queue, terminal states and per-target delta history |
| `backup_snapshots` | Retained snapshot IDs, run and target identity, tags, sizes and verification |

LabOps serializes runs and probes in PostgreSQL. A scheduled minute has a
stable run ID. Each queued task has a stable Job name so a controller restart
can resume observation. Workers run the deployed LabOps image in `backops`.
Only the key reader receives a service account token. A worker must match the
pending task and acquire the worker lock.

## Deployment

1. Install the [gateway schema](../labops/database/gateway-config-schema.yaml).
   Check that the database account in `labops-db-credentials` can create the
   backup tables, append audit entries and perform a cluster dump including
   role hashes. Protect the local SQL dump volume as credential-bearing data.
2. Prepare a dedicated rclone crypt remote and an independent Restic
   passphrase outside Git. Keep both in offline recovery custody. Seal the
   [two files](../k8s/backup-credentials.example.yaml) into the strict-scope
   `backops/backup-credentials` SealedSecret in the vault. The rclone file must
   contain all referenced sections. Initialize an **empty** repository once
   from a protected workstation using the file environment below and
   `restic init`. Never initialize over an inaccessible repository.
3. Provision the source claims below. Enable the Prometheus admin API on the
   internal service and restrict access to trusted clients. Check the API
   Service and endpoint selectors in the worker NetworkPolicy.
4. Set `resourceNames` in the Secret rule of
   [platform RBAC](../k8s/platform-rbac/backup.yaml) to every active key name.
   Refresh this list on each key rotation. The placeholder grants no access to
   existing keys. Obtain the names with
   `kubectl -n kube-system get secrets -l sealedsecrets.bitnami.com/sealed-secrets-key=active -o custom-columns=NAME:.metadata.name --no-headers`.
   Deploy platform permissions separately from the namespaced application.
5. Deploy the new image and the vault resource before setting
   `LABOPS_MUTATIONS=1`. Review **Remotes & Policy**, test the active remote,
   run a full backup and restore a sample. The enabled switch controls
   automatic runs. Manual operations remain available in operator mode.

### Source bindings

Use the existing Signal claim. For each other local source, prebind an alias
in `backops` using [the static volume template](../k8s/backup-source.example.yaml).
Set `CLAIM` and `NODE_PIN` from the target row and `SOURCE_PATH` to the verified
existing directory on that node. Render with
`envsubst < k8s/backup-source.example.yaml` for platform review. The local
volume retains the original directory. The binding size is nominal and
does not reserve disk space.

| Claim | Source root | Worker access |
| --- | --- | --- |
| `backup-k3s` | K3s server directory containing the SQLite database, token and encryption configuration | Read only |
| `signal-cli-data` | Existing Signal state PVC | Read only |
| `backup-grafana` | Grafana data volume directory | Read only |
| `backup-opencode` | OpenCode data volume directory | Read only |
| `backup-host` | Configuration tree containing `rancher/k3s` and `ssl` | Read only |
| `backup-tsdb` | Only the TSDB `snapshots` directory, created in advance and writable by Prometheus | Read and remove snapshots |

## Collector contract

The controller supplies `BACKUP_JOB` and invokes
`labops backup-worker --run-id ID --target ID`, then
`labops backup-worker --run-id ID --finalize`. A probe uses `--probe NAME`.
Workers mount the credential Secret read-only and copy the refreshable rclone
configuration to memory. Command output containing source data stays out of
run errors and audit entries.

* PostgreSQL stages `pg_dumpall` output. K3s and SQLite bundles use the SQLite
  online backup API and exclude journals. Host bundles stage selected regular
  files. File ownership and modes must be re-established during recovery.
* The key collector exports allowlisted active TLS Secrets as a Kubernetes
  List in memory. Prometheus creates an admin snapshot and the worker removes
  its directory after the archive attempt.
* Scheduled attempts check the local window before collection and upload.
  Overnight windows are supported. A scheduled Restic dry run compares new
  bytes with recent successful target deltas on the same remote. A spike
  pauses the run before upload. Investigate before overriding with a manual run.
* Finalization groups retention by target, prunes, checks metadata, samples
  data at the configured interval and reconciles the snapshot catalog.
  Verification alone skips retention. Footprint uses Restic raw-data statistics.
  The ratio divides retained logical bytes by stored blob bytes.
* Watchdog reports failed or delta-paused runs as critical. When scheduling
  is enabled, an overdue successful backup on the active remote is major.
  Verification alone does not refresh backup age. Signal `/backups` reads status.

## HTTP API

Traefik supplies the authenticated operator identity on the ingress listener.
The internal listener strips that identity. Signal uses an audience-bound
service token for overview reads. Mutations require JSON and operator mode.
A conflict response indicates work is already queued.

| Method and path | Body or result |
| --- | --- |
| `GET /api/backups/overview` | Policy, remotes, approved sources, targets, recent runs, active snapshots, next run, footprint and last deep check |
| `PUT /api/backups/settings` | All policy fields except `id` and `updated_at`. Use a five-field cron expression, IANA time zone and 24-hour times |
| `PUT /api/backups/remotes/{name}` | `label`, `rclone_remote`, `enabled`. Use a distinct remote name for a new repository |
| `POST /api/backups/remotes/{name}/test` | `{}` queues an rclone directory listing |
| `PUT /api/backups/targets/{id}` | `name`, `tier`, `schedule_mode`, `enabled`, `node_pin` and an approved `collector_type` plus `config_json` |
| `POST /api/backups/run` | `mode` is `full`, `critical_only` or `verify_only`. Optional `target_ids` selects enabled targets in scope |

## Disaster recovery

On an isolated recovery machine, mount the two recovery files at
`$RECOVERY_DIR` with private permissions. Set `REMOTE` to the repository's
rclone destination, including the colon. Select a snapshot by target and time.

```sh
umask 077
export RCLONE_CONFIG="$RECOVERY_DIR/rclone.conf"
export RESTIC_PASSWORD_FILE="$RECOVERY_DIR/RESTIC_PASSWORD"
export RESTIC_REPOSITORY="rclone:$REMOTE"
restic snapshots
restic check
restic ls "$SNAPSHOT_ID"
RESTORE_DIR="$(mktemp -d)"
restic restore "$SNAPSHOT_ID" --target "$RESTORE_DIR" --verify
```

Inspect the restored tree before importing. For PostgreSQL, use a clean
isolated destination with a distinct bootstrap administrator and review the
role definitions before loading. For SQLite, check each database before
replacing stopped service state.

```sh
psql -X -v ON_ERROR_STOP=1 -d "$RECOVERY_DATABASE" -f "$RESTORE_DIR/tmp/backup-stage/cluster.sql"
sqlite3 -readonly "$RESTORED_DATABASE" 'PRAGMA integrity_check;'
```

Restore the K3s database, original token and encryption configuration as a
matched set while the server is stopped. Restore the protected
`private/keys/keys.json` Secrets to the recovery cluster before starting its
sealing controller. Restore TSDB blocks to an empty data directory with
Prometheus stopped. Verify service health and remove temporary plaintext
after recovery.
