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
not published to a registry yet. Build from the repository root so the Go tests
can read the Kubernetes manifests they validate.

```bash
docker build --platform linux/arm64 -f labops/Dockerfile -t docker.io/mhmdzawi/labops:20261201-watchdog6 .
docker save docker.io/mhmdzawi/labops:20261201-watchdog6 \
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

The Watchdog page groups exactly 19 metric rules into Cudy Router,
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

`GET /api/watchdog` returns the policy, all 19 checks with per-entity readings,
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

Telemetry comes from pi-mix HTTP, the read-only Kubernetes APIs, and Prometheus.
Quota uses the active cycle from `/api/cudy/cycles` and measurements from
`/api/cudy/usage`. Legacy plans without an active cycle use the cap and reset day
from `/api/cudy/config`. Hourly deltas support stalled-counter checks.
Reconnects count distinct connection-up events in the last 60 minutes.
`/api/internal/rollup-health` supplies sensor values, sample times, and
dirty-hour lag. LabOps uses Redis for its own `backops:*` state.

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


## Trusted network devices and status summary (Watchdog v3)

The policy's `known_devices` registry is keyed by normalized uppercase MAC and
stores `mac`, `name`, `watch_presence`, and Unix `added_at`. The Watchdog page
shows live MAC/IP/throughput and lets operators trust connected clients, rename
saved devices, toggle presence watching, remove entries, or add a MAC manually.
All registry changes use the policy save/version check and mandatory audit reason.
Trust marks an identity for alerting; it does not change router access controls.

Migration from the 17-rule v2 policy preserves every existing rule and global
setting, adds the two device rules, and seeds the fresh current-client list as
trusted with presence watching off. The migration is audited as
`system-migration`. If a fresh client snapshot or durable commit is unavailable,
startup waits and retries; alarm evaluation and policy/mute writes stay blocked.
Later v3 restarts never auto-trust new devices or recreate removed entries.

`unknown_device_joined` emits Major per connected untrusted MAC, with IP,
hostname and Mbps context, and clears on disconnect or trust. Its cooldown is
1800 seconds. `known_device_presence` emits Info on a watched trusted MAC's
join and Cleared on leave or removal of its watch. Its 300-second cooldown
protects duplicate delivery; it does not periodically re-notify while online.
Missing/stale client lists retain active incidents and report unavailable,
rather than manufacturing disconnects. MAC state/history is bounded in RAM;
normal snapshots remain Redis-only and durable mirrors remain transition-only.

`GET /api/status/summary` is a read-only cached snapshot refreshed by the
30-second collector, independently of alarm enable switches. Requests never
fetch telemetry, evaluate alarms, write Redis, or query PostgreSQL. It returns:

- `sampled_at` and cache `age_sec`;
- `cudy.connected`, `band`, `ca_active`, `signal`, cycle `quota` in GiB/percent,
  and `clients` annotated with `trusted` and `friendly_name`;
- `sensors.temp_c`, `humidity_pct`, `light_raw`, `light_classification`, and
  per-stream `age_sec` (dark <80, bright >850, otherwise dim);
- `nodes[]` with name, CPU percent, load1, Ready, RAM and root disk resources
  (`used_gib`, `total_gib`, `used_pct`);
- `watchdog.counts` by active entity severity and unavailable readings, plus
  current `active_alarms` with identity, summary and diagnostics.

Node CPU is 100 minus the two-minute mean idle CPU percentage; load1 comes from
node-exporter. Both queries join exporter instances to node names. Missing or
stale values are JSON null with availability context, never invented zeroes.
The endpoint returns 503 until the first snapshot exists. The Watchdog snapshot
also includes current `clients` and `clients_error` for its trusted-device panel.

Signal's `/status` (`/lab`), `/sensors` (`/env`), `/nodes`, and `/devices`
(`/clients`) use exactly one summary GET and deterministic stdlib formatting.
`/status` includes active alarms and retains a short bot-runtime footer.
`/cudy`, `/alerts`, `/mute`, `/reset`, and `/help` remain supported. These
commands never call an inference backend; delivery still uses the existing
outbound-timestamp echo suppression. Large device lists are explicitly bounded
in chat while the full list remains available in the API/UI.
