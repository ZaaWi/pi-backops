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
docker build --platform linux/arm64 -t docker.io/mhmdzawi/labops:20261115-watchdog4 .
docker save docker.io/mhmdzawi/labops:20261115-watchdog4 \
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

The Watchdog page groups exactly 17 metric rules into Cudy Router,
Environmental Sensors, Data Pipeline, and Nodes & Cluster. Expand a card to
edit its conditions, severity, hysteresis clear margin, hold and cooldown.
Boolean faults have severity selectors without numeric threshold controls.
The audit-reason save bar is in normal document flow and appears only for
unsaved edits. Routing and mute changes apply without restarting the process.

Alarm tiers are `info`, `minor`, `major`, and `critical`; recovery emits
`cleared`. Delivery uses independent `notify_severities` booleans. Defaults
send Major, Critical and Cleared events, with Info/Minor visible in the UI.
Recipients default to `all`, dynamically resolving the active Signal account
and enabled authorized senders, without duplicate recipients or embedded PII.
Wired WAN and ambient-light limits are disabled by default.

`GET /api/watchdog` returns the policy, all 17 checks with per-entity readings,
and all recent alerts. `/api/watchdog/policy` remains an alias. `PUT` accepts
`{policy, reason, version}` with a reason of at least four characters; stale
versions return 409. `/api/control/watchdog` shares validation and auditing.
Flat v1 and the prior single-threshold schema-2 prototype migrate once to the
multi-condition schema. Explicit recipients (including `self`), mute and
namespace exclusions survive, together with custom thresholds, timing and
rule enable states. Obsolete prototype defaults become the new defaults.
Migration is audited as `system-migration`; policy edits use the operator.
Policies persist through the existing Redis/appdb HybridStore transaction.

Each alarm is identified by `rule_id:entity_id`: nodes and the three sensor
streams have independent incidents. The highest matching, held condition
wins. Initial activation, upward escalation and cooldown re-notification emit
an event; downgrade updates the same incident without a notification. A
condition remains latched until its hysteresis clear boundary is reached.
A final recovery emits a Cleared event with total outage duration. `flaps_24h`
counts completed recoveries in the preceding 24 hours. Every event/check has
cause, trend, suggested action and timing fields. The alert ring is bounded
to 100 events; the evaluator runs every 30 seconds and stops on cancellation.

Missing or invalid readings are immediately `unavailable`, never zero. They
reset unqualified holds and retain any active incident. After at least three
consecutive failed observations spanning 90 seconds, a Minor telemetry-gap
diagnostic is emitted; restoration emits a distinct Cleared diagnostic.
Freshness rules identify `dht11_temperature`, `dht11_humidity`, and `ldr`
separately. Disabled rules do not initiate source reads or evaluate conditions.

Runtime state and notification cooldowns survive restarts through Redis RAM
at `pi-mix:watchdog:state`. Snapshot wrappers contain version, entity states,
hold timers, outage starts, cooldown timestamps, recoveries and recent events.
Only alarm lifecycle/telemetry-gap transitions mirror a snapshot to
`appdb.gateway_config`, scope `watchdog_state`. Healthy/stable ticks and
cooldown re-notifications checkpoint Redis only. There are no per-tick SQL
reads or writes. A durable-mirror failure is logged while retaining RAM state.
No Watchdog path queries PostgreSQL `pi_mix` sensor history.

Telemetry sources are the fixed Pi HTTP API, bounded Redis RAM keys,
Kubernetes read APIs, and the fixed Prometheus HTTP API. Quota uses the
operator cap/reset date from `/api/cudy/config` and observed
`cycle.delta_bytes`; hourly deltas support a three-hour online stalled-counter
condition. Low-pace notices start on cycle day 22. Reconnects count distinct
connection-up events in 60 minutes. Sensor values/freshness come from
`pi-mix:raw:*`; dirty-hour lag reads a bounded metric inventory.

Node disk/RAM readings use Prometheus node-exporter metrics joined to
`node_uname_info`, without hardcoded node IPs or kubelet proxy permissions.
Disk used bytes are `size - free`; `avail` is reported separately, keeping
ext4 reserved blocks out of actual used space. RAM usage is
`MemTotal - MemAvailable`. Disk growth compares current used bytes with the
same metrics 24 hours earlier. Until that history exists the trend explicitly
says it is unavailable; it never fabricates zero growth.

The deployed `kps` chart remains pinned to `kube-prometheus-stack-84.5.0`.
Node exporter is enabled with its Service/listener and target port on 9101;
the-bear's pre-existing host exporter on 9100 is preserved. Reproduce only
the approved overrides with `--reuse-values` and the pinned chart:

```yaml
nodeExporter:
  enabled: true
prometheus-node-exporter:
  service:
    port: 9101
    targetPort: 9101
```

LabOps egress permits TCP 9090 only to Prometheus pods in monitoring.
SealedSecrets, Redis configuration, and unrelated workloads are excluded
from the LabOps/integrations rollout.

Signal polls `GET /api/alerts?since=<seconds>` every 15 seconds. The feed
filters by the exact enabled tiers and supplies a cursor watermark for omitted
UI-only events. Cursor boundary IDs persist with GET/SET at
`integrations:signal:alert_cursor`; first boot starts one minute in the past.
Bot formatting includes tier, summary, cause, trend, action and duration.
`/alerts` lists active entity severities/durations and enabled delivery tiers.
`/mute` and `POST /api/alerts/mute` update the same audited policy.
`POST /api/alerts/test` creates an audited Critical event and respects routing,
enable, tier selection and mute settings. Outbound timestamps suppress
self-talk echoes, and alert delivery never invokes inference. Delivery is
at least once across crashes, not a transactional notification queue.
