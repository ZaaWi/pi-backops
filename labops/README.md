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

## Watchdog & Alarm Policy

The dedicated **Watchdog** page contains routing, per-rule enable/severity/
threshold/duration/cooldown controls, live measured values, mute actions, test
alerts, and a change-reason save bar. Overview links to the same policy. A
sidebar badge counts firing rules. Changes apply without a process restart.

`GET /api/watchdog` returns `policy`, `checks`, all recent `alerts`, and a policy
`version`. `PUT /api/watchdog` accepts `{policy, reason, version}`; the reason
must contain at least four characters. `/api/watchdog/policy` is an alias, and
`/api/control/watchdog` uses the same validation and audited persistence path.
Versions reject stale editor saves. Schema-1 flat settings migrate once to the
structured rule map; the old default `self` becomes `all`. A later explicit
schema-2 choice of `self` is preserved. Migration and edits persist in
`appdb.gateway_config`, `appdb.audit_log`, and the Redis hot cache. All mutation
endpoints respect `LABOPS_MUTATIONS`.

Policy defaults enable cellular connectivity, RF/band/CA, quota, reconnect,
collector freshness, sensor/ingestion, node/workload and backup checks. The
wired DHCP WAN rule is disabled for LTE-primary installations. The existing
router-reboot rule is also configurable. Bandwidth hogs default to `info`;
the default minimum Signal severity is `warning`. Every alert remains in the
bounded 100-event UI ring even when it is below the delivery threshold.

Telemetry ticks read HTTP, Redis RAM, and Kubernetes only. They never query
sensor PostgreSQL history. The quota adapter reads the plan/reset day from
`/api/cudy/config`, requests `/api/cudy/usage?since=<cycle_start>`, and uses
`cycle.delta_bytes`. Its message states the first observed timestamp when
history does not cover the full billing cycle. Router monthly counters are a
fallback only when monthly statistics are enabled and the reset days agree.
Reconnects use deduplicated `connectivity`/`up` events in the last hour, with
`summary.reconnects_24h` deltas as a fallback. No nonexistent `modem` state is
required. Missing source data remains visibly `unknown`, never fabricated as
healthy. Pending sustained conditions expose `pending=true` until duration is
met; last state changes and live values are shown in the rules table.

Sensor checks cover temperature, humidity and light. Dirty-hour checks read
the bounded audited Pi/Cudy metric inventory without wildcard Redis discovery.
Cluster checks use the explicitly RBAC-bound overview namespaces. Cooldowns
use expiring `SET NX` keys with an in-memory fallback. Only enabled rules fetch
and evaluate their sources. Routing/mute changes preserve sustained evidence.

Signal Bot polls `GET /api/alerts?since=<seconds>` every 15 seconds. This feed
filters by `notify_min_severity` and includes a cursor watermark for omitted
UI-only events. The bot also checks severity defensively, advancing its cursor
past filtered events to prevent later replay. A missing cursor starts at
`int(time.time()) - 60`; timestamp-boundary IDs are persisted with `GET`/`SET`
under `integrations:signal:alert_cursor`. `all` resolves the active account and
all enabled authorized senders, deduplicating E.164 and UUID identifiers.
`/alerts` shows each rule's severity and the current Signal filter; `/mute`
updates the same audited policy. Delivery registers outbound timestamps before
self-talk echoes can be processed and never invokes inference.

`POST /api/alerts/test` creates an audited critical test event. It respects the
saved routing, master enable and mute policy. Test alerts do not change rule
health. The feed is bounded in memory and delivery is at least once across
crashes; it is not a durable notification queue.
