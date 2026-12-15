# Backup operations

## Deployment checks

1. Deploy the LabOps image containing the wizard and worker. Verify HTTPS,
   operator authentication and `LABOPS_MUTATIONS=1`. This flag enables all
   authorized LabOps mutations and the backup controller.
2. Give the LabOps database role migration privileges in `appdb`. Startup
   applies [versioned SQL](../labops/internal/db/migrations/) for gateway,
   audit, backup and Cassetto tables in one advisory-locked transaction.
   Verify schema creation and audit insertion.
   The PostgreSQL worker reads the newest complete daily dump from the
   read-only `backup-postgres` claim on the-bear. Even manual runs use the
   recovery point in the filename (UTC), produced at 03:15 UTC by
   `database/postgres-backup`. The worker rejects corrupt, empty or stale
   dumps using the freshness limit in hours. Protect these files as sensitive
   data and decompress the restored `cluster-*.sql.gz` before import.
3. Review [platform permissions](../k8s/platform-rbac/) and
   [backup RBAC](../k8s/backup-rbac.yaml). The application requires permission
   to synchronize PersistentVolumes and the key reader Role and RoleBinding
   in `kube-system`. Verify Argo CD project scope before sync.
4. Match [storage bindings](../k8s/backup-storage.yaml) to existing node
   directories and target pins. Confirm each claim is **Bound**. The retained
   volumes expose the K3s server, host configuration, Grafana and OpenCode
   directories read-only to workers. Signal uses its existing claim.
5. Enable the internal Prometheus admin API. Restrict access to trusted
   clients and verify the TSDB `snapshots` directory exists and is writable
   by Prometheus. The worker removes snapshots after collection.
6. Verify DNS, Kubernetes API, database, monitoring and public HTTPS access
   under the [worker network policy](../k8s/backup-networkpolicy.yaml).

After every sealing key rotation, update the key reader's `resourceNames`
with the exact names returned by this read-only query.

```sh
kubectl -n kube-system get secrets \
  -l sealedsecrets.bitnami.com/sealed-secrets-key=active \
  -o custom-columns=NAME:.metadata.name --no-headers
```

## Connect storage

Open **Backups → Remotes & Policy → Connect Cloud Storage**. Check the
active remote. Enter an audit reason of at least four characters without
credentials. Choose a dedicated destination for a new repository.

| Mode | Required action |
| --- | --- |
| Google Drive | Optionally enter a desktop client ID and secret. Select **Open Google Sign-In** and grant consent. Paste the loopback address or its authorization code within ten minutes, even if the redirect page fails to load. |
| S3 / R2 / Backblaze | Enter an HTTPS endpoint, existing bucket, region and scoped access keys. Use the provider's S3-compatible API. |
| Custom rclone.conf | Paste a self-contained configuration and remote path. Supported backends include Drive, S3, B2, OneDrive, Dropbox and crypt. Local paths, external helpers and unsupported options are rejected. |

Drive and S3 generate fresh crypt keys under `backops-restic` by default.
Leave **Repository Passphrase** blank to generate a new one. For an existing
repository, import the original configuration and passphrase. Replacing the
shared Secret affects every remote. Retain the previous recovery bundle.

1. Select **Connect & Initialize Repository**. LabOps writes only
   `backops/backup-credentials` and queues a worker probe. Keep the Secret
   outside Git, SealedSecrets and Argo CD management.
2. Immediately download **backup-recovery.txt**. Store it in a password
   manager and remove the local plaintext copy. Downloading, dismissing or
   leaving the panel clears the one-time recovery data.
3. Check the masked checksum and wait for the repository test to succeed.
   **Configured** indicates key presence only. **Test Connection & Init Repo**
   retries the probe. Initialization requires Restic's missing-repository
   result. For access failures, verify the provider, path and original keys.
4. Review schedules, upload window, retention, disk margin and verification
   frequency. Run a full backup and restore a sample before relying on it.

## Routine operations

Use **Backup Targets** to select approved sources, node pins, tiers and
schedules. Only one run or probe can proceed at a time. Check **Run History**
for failures, deferred windows and delta pauses. Investigate unexpected
growth before starting a manual run. **Verify Repository** checks retained
data without pruning or refreshing backup age. Use **Snapshot Browser** to
select a restore point by target and time.

Credential requests require authenticated HTTPS and operator mode. Supply
`X-Audit-Reason` for GET requests and `reason` in POST JSON. Send Google
client secrets only in the connect body.

| Endpoint | Operation |
| --- | --- |
| `GET /api/backups/credentials/status` | Read key presence, masked digests and provider label |
| `GET /api/backups/oauth/google/url` | Start Google consent with optional `client_id` and a browser-bound verifier |
| `POST /api/backups/credentials/connect` | Save `google_drive`, `s3` or `custom_rclone` credentials. Set `init_repo` for a probe and supply the current `replace_checksum` for replacement |
| `POST /api/backups/credentials/test` | Queue an initialization probe with existing credentials |

## Recovery

On an isolated machine, place the configuration below the bundle marker
in `rclone.conf` and only the passphrase value in `RESTIC_PASSWORD`. Use
private files in a memory-backed recovery directory. Set `RESTIC_REPOSITORY`
to the value in the bundle. Never source the bundle as a shell script.

```sh
umask 077
export RCLONE_CONFIG="$RECOVERY_DIR/rclone.conf"
export RESTIC_PASSWORD_FILE="$RECOVERY_DIR/RESTIC_PASSWORD"
export RESTIC_REPOSITORY
restic snapshots
restic check
restic ls "$SNAPSHOT_ID"
RESTORE_DIR="$(mktemp -d)"
restic restore "$SNAPSHOT_ID" --target "$RESTORE_DIR" --verify
```

Inspect restored files and re-establish ownership and modes. Review role
definitions before importing a PostgreSQL dump into a clean destination.
Check SQLite integrity before replacing stopped service state. Restore the
K3s database, token and encryption configuration together while stopped.
Restore the protected sealing keys before starting the sealing controller.
Restore TSDB blocks into an empty data directory with Prometheus stopped.
Verify services and remove temporary plaintext.
