# LabOps

LabOps serves the operations UI and API in `backops`. The dashboard shows
nodes, workload and service health, scheduled jobs, and approved configuration
metadata. Traefik provides authentication for the HTTPS route. See the
[HTTPS operator guide](../docs/LABOPS-HTTPS.md) for access and troubleshooting.

## Server and worker

The image runs `labops serve` by default. The server applies embedded SQL
migrations under a PostgreSQL advisory lock before starting either listener.
Backup Jobs invoke `labops backup-worker` from the same image. Configure
service addresses and namespaces in [the deployment](../k8s/labops.yaml).
`DEFAULT_TIMEZONE` overrides `TZ` and defaults to `Africa/Tripoli` when both
are unset.

Traefik sends authenticated requests to `LISTEN_INGRESS_ADDR` (default
`:8081`). Keep this listener behind the trusted proxy. The internal listener
(`LISTEN_INTERNAL_ADDR`, default `:8080`) strips `X-LabOps-User` and only
accepts health and readiness checks, alerts, status summaries, backup
overviews and the Signal bot's alert mute operation.

Existing API paths and the following v2 paths use the same authorization
and validation. Send mutations as JSON with a `reason` of four or more
characters or the equivalent `X-Audit-Reason` header. Keep credentials
out of reasons. The UI prompts for a reason when a form lacks that field.

| Area | Example paths under `/api/v2/` |
| --- | --- |
| Compute | `compute/nodes`, `compute/workloads`, `compute/services`, `compute/routes`, `compute/cronjobs` |
| Network | `network/cudy`, `network/cycles`, `network/devices` |
| Connectors | `connectors/signal/account`, `connectors/webhooks`, `connectors/storage/credentials/status`, `connectors/ai/nvidia` |
| Runtimes | `runtimes/signal-bot/senders`, `runtimes/ai-gateway` |
| Operations | `backups/overview`, `cassetto/status`, `jobs`, `watchdog`, `audit?scope=compute&page=1&page_size=25` |

For a rollout, POST to `compute/deployments/{namespace}/{name}/restart`.
For a scheduled job, POST to `compute/cronjobs/{namespace}/{name}/suspend`
or replace `suspend` with `resume`. Kubernetes RBAC limits operations to
the resources named in [platform RBAC](../k8s/platform-rbac/).

## Runtime controls

The deployment enables operator mode with `LABOPS_MUTATIONS=1`. Set it to
`0` to disable changes and backup reconciliation. [Backup operations](../docs/BACKUP.md)

Operator writes require the applicable permissions and an
audit reason of at least four characters. Open **Audit log** to
review recent changes. [Runtime control policy](../docs/GOVERNANCE-POLICY-2026-09-16.md)

**Plan & Billing Cycles** is a read-only view of Cudy allowances, renewals,
Night / Free Windows, and usage from pi-mix. Manage the plan in the pi-mix
dashboard. The Signal Bot page shows the bot's workload health, live settings,
linked account, and masked sender list. [Signal operations](../deploy/integrations/USAGE.md)

LabOps uses Redis for hot configuration and Watchdog state, and PostgreSQL for
durable settings and audit entries. Database and Redis connection settings
come from [the vault contract](../k8s/labops-db-credentials.example.yaml).

## Cassetto

Open **Operations → Cassetto** (`#/cassetto`). Choose **Use Shared Backup
Remote (Google Drive)** to reuse the authorization in `backops/backup-credentials`.
LabOps copies the base remote into Dimora with fresh encryption keys. Use a new
folder outside the backup tree (default `dimora-cassetto`). Later changes to
the backup Secret do not update Dimora's copy.

**Use Separate Account** offers Google Drive sign-in, S3/R2 and custom rclone
configuration. Choose a provider with checksum support. Save the one-time
`cassetto-recovery.txt` in a password manager. Keep the Dimora database and
volume backups for metadata and pending originals.

Disconnect leaves the encrypted configuration in Dimora. Use **Resume Saved
Connection** to reconnect with those keys. Creating another vault generates
new keys and can make cloud-only originals inaccessible.

LabOps uses `CASSETTO_OPS_TOKEN` from `labops-db-credentials`. Its
`DIMORA_OPS_URL` defaults to the internal home-keep Service over HTTP.
The bearer token and write-only rclone configuration require a protected
network path. Use encrypted pod networking or a protected transport before
provisioning credentials. LabOps audits requests before forwarding them.
Dimora stores the configuration encrypted at rest.

Watchdog requires Dimora's aggregate `oldest_staged_at` for the 48-hour
check. Disconnected or unreachable vaults produce no telemetry alerts.
Signal reads the cached LabOps summary without access to vault credentials.

## Watchdog

Open **Watchdog** to inspect Cudy router, sensor, data pipeline, and cluster
alarms. Each rule shows its latest observation and condition thresholds.
Unavailable telemetry is reported separately from active alarms.

In operator mode, edit the policy, choose **Review unsaved changes**, and
supply an audit reason before saving. Severity tiers are independently routed
to Signal. Muting pauses delivery while checks continue. The trusted-device
registry labels MAC addresses and controls presence alerts.

| Endpoint | Purpose |
| --- | --- |
| `/healthz`, `/readyz` | HTTP process health |
| `/api/overview` | Inventory and warnings |
| `/api/watchdog` | Policy, live checks, and recent transitions |
| `/api/status/summary` | Cached telemetry used by Signal commands |
| `/api/control/cudy-cycles` | Read-only billing ledger |

Clients updating the Watchdog policy send `policy`, `reason`, and the
current `version` to `PUT /api/watchdog`. On HTTP 409, reload the policy
before retrying.

## Local build

Build the UI before running Go checks because the server embeds the compiled
assets. CI uses the same npm lockfile as the container build and publishes
AMD64 and ARM64 images. The deployed image is recorded in
[the application manifest](../k8s/labops.yaml).

```sh
(cd ui && npm ci && npm run build)
go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=0 go build ./cmd/labops
```

## Jobs

Open **Operations → Jobs** (`#/jobs`) for the live queue and paginated history.
Times use the backup policy timezone. The summary covers both sources and
counts completions over the preceding 24 hours. Deferred and delta-limited
backups appear as partial with their original reason. Cancelling a backup
stops its Kubernetes worker and skips remaining tasks. Completed transfers
and snapshots are retained.

LabOps stores the last 200 completed Cassetto operations in appdb. It samples
Dimora's latest sync every five seconds, including while the UI is closed.
Only the latest sync can be recovered after an outage. Transfer estimates
use changes in queue and cache totals, which concurrent uploads may affect.
Dimora does not expose cancellation.

For the PostgreSQL ledger integration test, set `JOBS_TEST_DSN` to a
keyword/value connection string for a disposable database where the user
can create schemas, then run `go test -race ./...`.
