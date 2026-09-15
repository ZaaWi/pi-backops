# Lab control-plane review

Reviewed: 2026-09-16

## Recommendation

Retire the name **Agent UI** and rebuild it as **LabOps Control Plane**. Use
`labops` for the product/namespace naming and “LabOps” in the navigation title.
The name covers LLMs, integrations, nodes, storage, and operations without
making the panel sound like an autonomous reporting agent.

Do not turn the panel into a generic Kubernetes dashboard or YAML editor. It
should expose a small, typed set of safe operations for this lab.

## MVP delivered

The first read-only implementation now lives under `labops/` and is deployed
in the `labops` namespace on `the-bear`:

- ClusterIP only; access with `kubectl -n labops port-forward service/labops 8080:8080`.
- Static embedded UI plus a typed `/api/overview` endpoint.
- Reports nodes, selected workloads/services, CronJob suspension, approved
  non-secret ConfigMap metadata, and safe read warnings.
- No HTTP mutation methods, no Secret RBAC, no NodePort, no Ingress, and no
  arbitrary Kubernetes API proxy.
- Image is locally loaded and pinned by deployment tag/digest until a registry
  workflow is selected.

### Implementation checkpoint

- [x] Replace the flat MVP page with the LabOps operations console: health
  summary, status chips, warning states, responsive tables, navigation, and
  inventory filtering.
- [x] Add explicit loading, refresh, API-failure, and empty states; keep the
  read-only boundary visible in the page chrome.
- [x] Add embedded-UI contract tests and JavaScript syntax checks.
- [x] Add `scripts/labops-tunnel.sh`, which selects free local/remote ports and
  supports SSH wrappers through `LABOPS_SSH_COMMAND`.
- [ ] Select and document the operator authentication boundary before adding
  any write endpoint. Port-forward remains the safe default for now.
- [x] Enable and verify K3s Secret encryption at rest before implementing
  write-only credential rotation. On 2026-09-16, the single K3s server was
  restarted with encryption enabled, existing Secrets were re-encrypted, and
  status reached `Enabled / reencrypt_finished` with matching hashes.
- [x] Create a root-only pre-change recovery snapshot at
  `/var/backups/k3s-pre-secrets-encryption-20260916/state-db.tgz`. Retain it
  until an off-host encrypted backup is available; it contains the former
  unencrypted datastore and must not be exposed or committed.
- [x] Remove `kubectl.kubernetes.io/last-applied-configuration` from all 37
  Secret objects. This changed metadata only and prevents client-side-apply
  annotations from retaining plaintext Secret manifests.
- [ ] Rotate credentials that may have existed in previously exposed
  manifests, one dependency at a time, with service-specific verification.
- [x] Close the legacy Agent UI NodePort. Its Deployment remains available
  behind an internal ClusterIP as a rollback fallback; LabOps is the only
  supported operator surface.
- [ ] Remove the legacy Agent UI only after a migration check and an explicit
  rollback window.

The old Agent UI remains available as a rollback fallback and has not been
removed yet.

## What the audit found

### Current Agent UI

- It is a single Python standard-library server and a large inline HTML page in
  one ConfigMap.
- It runs `python:3.11-alpine` by mutable tag, has no readiness/liveness probe,
  resource policy, or explicit container security context.
- It is exposed as an unauthenticated `NodePort` on `30080` on every node.
- Its ServiceAccount can read Jobs, Deployments, and Pods cluster-wide, and can
  update one Signal ConfigMap. The old Job create/delete permission has been
  removed, but the UI still carries legacy job-history code.
- `/api/status` reports OpenCode Jobs and every Deployment in `llms`, so the
  page is stale and misleading after the reporting freeze.
- `/api/signal-config` accepts an untyped arbitrary JSON object, merges it into
  a ConfigMap, and has no authentication, CSRF protection, audit record,
  optimistic concurrency check, or per-field authorization.
- The browser talks to a backend that holds a Kubernetes ServiceAccount token;
  there is no user identity or operator audit trail.

### Runtime-modifiable state today

| Area | Current mechanism | Problem | Proposed owner |
|---|---|---|---|
| Provider credentials | Kubernetes Secret `gateway/litellm-keys` | No provider keys currently; no safe operator workflow; values must never be returned to a browser | LabOps credential workflow plus Sealed Secret/external store |
| LiteLLM aliases/routes | `gateway/litellm/config.yaml` projected through a ConfigMap | YAML edit plus rollout; no typed validation or change history | Gateway policy API with validation and controlled rollout |
| Signal bot settings | `integrations/signal-bot-config` ConfigMap, refreshed every 10 seconds | Live, but currently edited by an unsafe ad-hoc endpoint | Typed Signal policy API |
| Signal account/allowlist | `integrations/signal-bot-runtime` Secret | Correctly separated from normal settings, but no rotation UX | Write-only masked credential/identity workflow |
| Local model runtime | Kubernetes Deployment and PVC manifests | Infrastructure state, not ordinary user preferences | LabOps read-only inventory plus approved lifecycle actions |
| Reporter suspension | CronJob manifests and live `suspend` fields | Must remain declarative and protected from accidental re-enable | LabOps status/action with explicit confirmation |
| Nodes, storage, workloads | Kubernetes API | Generic object access is too broad for a custom panel | Narrow read-only inventory adapter |

The right design is not “replace every YAML file with a database.” Keep
topology, RBAC, security policy, and defaults in Git. Put deliberately mutable
runtime policy behind typed APIs with validation, authorization, versioning,
and an audit trail.

## Proposed architecture

```text
Operator browser
      |
      | authenticated HTTPS (initially port-forward only)
      v
LabOps web/API
      |
      | narrow, explicit Kubernetes RBAC
      |-- read-only inventory: nodes, pods, events, health, metrics links
      |-- typed policy: Signal settings, gateway aliases, provider metadata
      |-- approved actions: restart, rollout, suspend; no arbitrary API proxy
      |-- write-only credential rotation; never read Secret data
      `-- structured audit events without prompts or credential values
      |
      +--> ConfigMaps / custom policy resources
      +--> selected Secrets or external-secret backend
      `--> rollout/reload operations for approved workloads
```

### Source-of-truth boundary

1. **Git/YAML:** namespaces, Deployments, Services, NetworkPolicies, RBAC,
   PodSecurity labels, default routes, and the LabOps allowlist.
2. **Typed runtime policy:** a small set of versioned policy resources or
   explicitly owned ConfigMaps. Every edit carries a resource version, actor,
   timestamp, reason, and before/after summary (never secret values).
3. **Credentials:** Kubernetes Secrets only as a runtime delivery mechanism.
   Prefer Sealed Secrets or an external secret provider as the durable source;
   do not put plaintext values in Git or a normal ConfigMap.
4. **Generated workloads:** the API updates only resources it owns and records
   the rollout result. A later Git reconciliation must not silently erase a
   UI-managed setting; ownership must be explicit.

Argo CD is already installed but currently manages only `database` and `iot`,
not this LLM repository. It should be adopted deliberately for deployment
reconciliation later, not mixed into the first UI rewrite. Argo's model is that
Git is the desired state and live edits become drift, so a UI edit must either
create a reviewed Git change or target a clearly designated runtime-policy
resource. ([Argo CD model](https://argo-cd.readthedocs.io/en/stable/))

## Credential UX

The UI should make credentials easy to manage without making them visible:

- provider cards show `configured / not configured`, key name, last rotation,
  and a non-reversible fingerprint or last-four marker;
- “Add” and “Rotate” accept a value once over authenticated TLS and immediately
  write it to the approved Secret/external-secret workflow;
- the API never returns a key, logs request bodies, stores it in a ConfigMap, or
  includes it in audit events;
- “Remove” requires an explicit confirmation and names the dependent gateway
  aliases; deleting a key must not silently change `local-private` behavior;
- rotation reports whether the dependent workload reloaded successfully;
- the UI cannot list arbitrary Secrets and cannot read the Secret it writes.

K3s Secret encryption is now enabled with the default AES-CBC provider and
existing Secret rows have been re-encrypted. The LabOps ServiceAccount still
has no Secret permission, and the Sealed Secrets controller is healthy but no
provider credential resources have been introduced. The write-only rotation
workflow still needs an explicit Sealed Secrets versus external-provider
decision for its durable source of truth. K3s documents that
encryption requires a server restart; Kubernetes likewise recommends
encryption at rest, least-privilege Secret RBAC, and considering an external
Secret store.

The annotation cleanup is complete. Credential rotation is intentionally not
automatic: changing database, Signal, Argo, or integration credentials without
their dependent rollout and recovery checks could cause an avoidable outage.
([K3s Secret encryption](https://docs.k3s.io/security/secrets-encryption),
[Kubernetes Secret guidance](https://kubernetes.io/docs/concepts/configuration/secret/))

## Proposed screens

### Overview

Node readiness, CPU/memory/disk pressure, gateway and Ollama health, Signal
connectivity, suspended automation, recent warnings, and the last successful
reconciliation.

### LLM platform

Installed local models, model digest/size, canonical Ollama status, gateway
aliases, request latency/error summaries, and explicit local/cloud privacy
labels. A warm/stop action should be offered only after a lifecycle controller
exists; the UI must not patch replicas itself.

### Providers and credentials

OpenRouter, NVIDIA, and future providers with masked status, allowed model
aliases, privacy policy, budget status, rotate/remove actions, and a clear
“private traffic never uses this provider” indicator.

### Integrations

Typed Signal settings with validation and a preview of effective configuration;
connection health; whitelist add/remove operations; no raw Secret editor.

### Operations

Only approved actions: rollout restart, inspect events, suspend/resume a named
automation, and apply a reviewed gateway policy. Every mutating action requires
confirmation, reason, resource-version check, and an audit entry.

### Audit and diagnostics

Operator, action, target, result, timestamp, and safe diff summary. Include
links to Grafana/Argo where those systems are authoritative. Do not duplicate
prompt content, tokens, API keys, or full Kubernetes Secret objects.

## Build plan

### Phase A — secure foundation

- Keep the current Agent UI unchanged as a fallback, but stop adding features.
- Deploy `labops-api` and `labops-web` in parallel under a ClusterIP; use
  `kubectl port-forward` until authentication is selected.
- Pin images, add probes/resources/security contexts, and apply `restricted`
  Pod Security labels where compatible.
- Implement read-only overview endpoints and tests first.
- Define the exact allowed namespaces/resources in code and RBAC.

### Phase B — replace the unsafe settings path

- Add a typed Signal policy endpoint with allowlisted fields and validation.
- Use resource-version compare-and-swap so concurrent edits fail clearly.
- Add structured audit events and an operator identity boundary.
- Remove the old Agent UI ConfigMap-write path only after parity tests pass.

### Phase C — credentials

- Enable/verify K3s Secret encryption and choose Sealed Secrets versus an
  external provider as the durable source.
- Implement write-only provider-key rotation with dependent rollout health.
- Add provider model allowlists, privacy labels, and budget gates before any
  Internet egress is enabled.

### Phase D — gateway policy

- Define a typed route/alias policy for LiteLLM local lanes first.
- Validate route targets, timeouts, fallback direction, and the invariant that
  `local-private` cannot point to a cloud provider.
- Render/apply the ConfigMap and restart LiteLLM through one controlled path.
- Add a preview/diff view before applying.

### Phase E — operations and retirement

- Add read-only events/log links and approved rollout/suspension actions.
- Migrate the Agent UI users to LabOps, then remove its NodePort and workload.
- Move ownership into Argo CD only after the repository remote and desired-state
  workflow are established.

## Explicit non-goals

- No arbitrary `kubectl` console or YAML editor in the browser.
- No cluster-admin ServiceAccount.
- No Secret listing or Secret-value read endpoint.
- No automatic cloud fallback for private data.
- No direct model Deployment scaling from the UI or clients.
- No reporting reactivation as part of this control-panel project.

## Decision needed before implementation

The first implementation choice is the authentication boundary: keep LabOps
ClusterIP-only and access it by port-forward during the MVP, or configure an
existing identity provider/reverse-proxy path before exposing an Ingress. The
cluster currently has Argo CD and Traefik but no ready OIDC/Dex deployment for
LabOps, so port-forward is the safest initial default.
