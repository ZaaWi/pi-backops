# LabOps Control Plane

LabOps is the operational control plane for the homelab. It combines health
and inventory views with a deliberately narrow catalog of validated, audited
runtime changes. It does not expose a generic Kubernetes proxy or raw Secret
editor.

The first-class **Signal Bot** section manages assistant behavior, routing,
privacy, its active linked Signal account, and a labelled/masked sender
allowlist. Normal settings are written to the live
`integrations/signal-bot-config` ConfigMap and observed by the bot within about
10 seconds, without a YAML edit, redeploy, or restart. Account and allowlist
changes use concurrency-guarded updates to the write-only
`signal-bot-runtime` Secret and are hot-refreshed by the bot. Linking uses a
short-lived QR code; raw phone numbers are never returned to the browser.

OpenRouter keys are validated against the provider's key-metadata endpoint,
then activated through LiteLLM's reusable-credential API. The recovery Secret
is updated with a resource-version guard; a conflicting write rolls the live
credential back. Normal key rotation makes no inference request and does not
restart LiteLLM. NVIDIA remains on the explicitly labelled rolling activation
path until it receives the same provider-specific implementation.

## Local test

```bash
make test-labops
```

The Make target type-checks and builds the embedded SPA before running the Go
tests, matching the multi-stage container build.

## Build for the Pi control-plane node

The current lab image is loaded directly into the-bear's K3s containerd and is
not published to a registry yet:

```bash
docker build --platform linux/arm64 -t docker.io/mhmdzawi/labops:20260924-keyfix1 .
docker save docker.io/mhmdzawi/labops:20260924-keyfix1 \
  | ssh the-bear 'sudo -n k3s ctr images import -'
```

Then validate and apply the manifests from `the-bear` using the normal
server-side dry-run workflow:

```bash
kubectl apply --dry-run=server -k labops/
kubectl apply -k labops/
kubectl -n labops rollout status deployment/labops --timeout=180s
```

Normal access is now **https://labops.pi**, protected by Traefik BasicAuth and
a private lab CA. See [HTTPS setup and renewal](../docs/LABOPS-HTTPS.md) for the
one-time device trust installation. The existing username/password is unchanged.

For maintenance only, local access remains available:

```bash
kubectl -n labops port-forward service/labops 8080:8080
```

Open `http://127.0.0.1:8080`. The tunnel bypasses ingress authentication and
requires authorized Kubernetes/SSH access. There is no LabOps NodePort.

To avoid collisions with stale remote port-forwards, use the repository helper;
it selects an available local and remote port automatically:

```bash
./scripts/labops-tunnel.sh
```

If the local environment uses a wrapper around SSH, set it explicitly:

```bash
LABOPS_SSH_COMMAND='cluster ssh' ./scripts/labops-tunnel.sh
```

## Scope

The dashboard shows nodes, selected workloads, services, CronJob suspension,
approved non-secret ConfigMap metadata, and safe read/API warnings. Mutation
requests require `LABOPS_MUTATIONS=1`, a catalogued scope, validation, and an
audited reason. Secret values are write-only and responses expose only a short
checksum (plus the final four characters for provider keys). LabOps does not
offer arbitrary resource editing, deletion, or shell access.

## Unified Watchdog

LabOps evaluates router, sensor ingestion, and cluster checks every 30 seconds.
The Overview page shows healthy, pending, firing, unknown, and disabled checks,
plus active alerts. Control → Watchdog edits thresholds, domain enable flags,
recipients, exclusions, and mute state through the existing audited `appdb`
configuration store. Overview's quick mute requires a change reason. All writes,
including Signal mute commands, respect `LABOPS_MUTATIONS`.

Telemetry ticks read the IoT API and Redis RAM only, never sensor PostgreSQL
history. Freshness checks cover temperature, humidity, and light. Dirty-hour
checks cover the audited Pi and Cudy metric inventory, including inactive
wireless counters; no wildcard Redis discovery permission is required. Workload
checks cover the explicitly RBAC-bound overview namespaces, including `cudy`,
`database`, and `monitoring`. Missing/failed reads appear as unknown rather than
healthy. Cooldowns use expiring `SET NX` keys under `pi-mix:watchdog:*`, with an
in-memory fallback. The latest 100 alert events remain in process memory.

Signal Bot polls `GET /api/alerts?since=<seconds>` every 15 seconds using
`LABOPS_URL`. Recipients resolve at delivery time: `self` is the active account,
`all` adds enabled authorized senders, and explicit CSV entries accept E.164 or
Signal UUID identifiers. No destination is compiled into the service. Muted or
disabled alerts advance the cursor without delivery. Redis cursor persistence
uses only `GET`/`SET` under `integrations:signal:alert_cursor`, retaining IDs at
the boundary second. A missing cursor starts at the current time. Delivery
retries pending events and is at least once across crashes; the bounded feed is
not a durable notification queue.

`/cudy` reads live router state/usage/events, `/alerts` shows Watchdog health,
and `/mute [minutes|off]` updates the shared audited mute through
`POST /api/alerts/mute`. Commands and alerts bypass inference. Alert delivery
uses the same outbound timestamp registry as ordinary replies, including each
successful chunk before a later chunk can fail, to suppress self-talk echoes.
