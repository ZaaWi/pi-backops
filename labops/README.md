# LabOps

LabOps serves the operations UI and API in `backops`. The dashboard shows
nodes, workload and service health, scheduled jobs, and approved configuration
metadata. Traefik provides authentication for the HTTPS route. See the
[HTTPS operator guide](../docs/LABOPS-HTTPS.md) for access and troubleshooting.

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
go test -count=1 ./...
```
