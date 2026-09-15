# Hybrid LLM Lab: Audit, Decisions, and Roadmap

Last updated: 2026-09-16

## Purpose

This document is the working source of truth for cleaning up and evolving the
home-lab LLM setup. It records what exists, what is broken or unclear, the
desired outcome, and the work that remains.

No deployment should be treated as production-ready merely because manifests
or experimental code exist. A task is complete only after its source is under
version control, it has been deployed intentionally, and its behavior has been
verified on the live cluster.

## Desired outcome

Build a hybrid and flexible LLM platform that can:

- Run local models on the lab, primarily on `vaio-server`.
- Route requests to local Ollama models when privacy, offline operation, or
  experimentation matters.
- Route requests to OpenRouter, NVIDIA NIM, or other cloud providers when more
  capability or capacity is needed.
- Expose one stable, OpenAI-compatible endpoint to clients, regardless of the
  selected backend.
- Support explicit model selection as well as controlled fallback chains.
- Keep credentials, privacy policy, budgets, and routing behavior centralized.
- Scale local models safely without several independent components fighting
  over the same Deployment.
- Remain understandable and recoverable after a node rebuild.

## Decisions already made

- [x] The lab will support both local and cloud LLMs.
- [x] The design will be hybrid rather than tied to one provider.
- [x] Existing local models remain part of the platform.
- [x] Heavy local inference should normally run on `vaio-server`.
- [x] Reporter CronJobs should be stopped; reporting automation is out of scope
  until the LLM foundation is cleaned up.
- [x] API credentials must not be committed as plaintext.
- [x] Cloud routing must be opt-in for private lab, sensor, or personal data.

## Current architecture

| Area | Current state |
|---|---|
| `llms` namespace | One supported `ollama` Deployment is warm on `vaio-server`; seven legacy model-named Deployments remain at zero pending later cleanup |
| Model storage | One shared 50 GiB local-path PVC on `vaio-server` |
| Direct reporter | `iot/llm-reporter` is suspended; its node-local image remains only as evidence |
| Legacy reporter | `opencode/iot-report` is suspended, with old failed Jobs retained |
| OpenCode | One server remains on `vaio-server`, but it is outside the supported LLM path |
| Signal integration | Running against canonical Ollama without permission to scale Deployments |
| Agent UI | Running on NodePort `30080`; manual reporting returns HTTP 410 and Job mutation RBAC is removed |
| LiteLLM | Deployed in `gateway` as the supported local-only OpenAI-compatible endpoint |
| Go proxy | Quarantined learning implementation under `gateway/goproxy`, not deployed and set to zero replicas |
| Deployment ownership | Mostly manual `kubectl apply`; relevant workloads are not tracked by Argo CD |

## Immediate operational milestone: stop reporters

Goal: no scheduled component should wake a model or publish an automated report
while the platform is being reorganized.

- [x] Suspend `iot/llm-reporter`.
- [x] Confirm `opencode/iot-report` is suspended in the live cluster.
- [x] Verify both CronJobs show `SUSPEND=true`.
- [x] Verify no reporter Job is active.
- [ ] Decide whether retained failed/completed reporter Jobs should be kept for
  evidence or removed later.
- [x] Disable or remove the Agent UI's manual reporter trigger so it cannot
  create Jobs from the legacy CronJob template.
- [x] Record the suspension declaratively in the eventual source of truth so a
  later apply or recreation cannot silently re-enable reporting.

This milestone is complete. The old Jobs remain untouched as audit evidence.

## Remediation completed on 2026-09-15

- Consolidated the former `openrouter/` work into this repository under
  `gateway/` and created branch `work/hybrid-llm-platform`.
- Captured a non-secret live inventory, local model catalog, image digests, and
  storage facts in `LIVE-INVENTORY-2026-09-15.md`.
- Deployed one pinned, probed, resource-bounded Ollama runtime using the
  existing model PVC; verified the installed Qwen model remains available.
- Migrated Signal to canonical Ollama, removed its model-scaling behavior and
  permission, and passed all 56 integration tests.
- Deployed pinned LiteLLM with two local-only aliases, restricted network
  policy, authenticated model listing, and a successful end-to-end completion.
- Deployed the read-only LabOps Control Plane MVP in parallel with the legacy
  Agent UI; it is ClusterIP-only, port-forward accessed, and denied Secret and
  mutation permissions.
- Suspended both reporters, disabled the Agent UI trigger, and removed the UI's
  Job create/delete permissions.
- Removed personal phone numbers from repository files and moved live Signal
  account/allowlist data into an existing runtime Secret without printing it.
- Repaired the Go proxy's crash and fail-open defects, constrained its upstream
  allowlist, added tests, and kept it explicitly undeployed.

## Audit findings

The findings below are the pre-remediation snapshot. Items marked as completed
in “Remediation completed” describe the current state; unresolved findings
remain active risks.

### 1. Source of truth and repository state

- `llm/` is a Git repository, but it has no configured remote.
- `llm/README.md` and `llm/Makefile` are modified.
- The complete `llm/deploy/integrations/` implementation is untracked.
- `openrouter/` is not a Git repository.
- The source for the live `iot/llm-reporter` was deleted from the current
  `llm/` tree, although its CronJob and node-local image still exist.
- Applying Kustomize without pruning has accumulated old generated ConfigMaps.

Risk: the live cluster cannot be reconstructed confidently from the current
workspace.

### 2. Competing model lifecycle controllers

The same `ollama-qwen25-coder` Deployment can be scaled by:

- `iot/llm-reporter`
- `opencode/iot-report`
- `integrations/signal-bot`

Each controller assumes that it owns the model lifecycle. One controller can
scale the model down while another request is still using it.

Required direction: select one model-lifecycle mechanism. Clients and gateways
should request model availability from that mechanism instead of directly
patching Deployment replicas independently.

### 3. Local Ollama farm

The seven model-named Deployments are almost identical generic Ollama servers
sharing one model directory. Their names do not enforce which model is served.

Missing operational controls:

- Resource requests and limits
- Startup, readiness, and liveness probes
- Pinned image versions or digests
- Model-presence validation
- Safe concurrency limits for the Vaio's memory
- A documented inventory of models actually present on disk
- A backup/recovery policy for the local-path PVC

The model and OpenCode PVCs use a `Delete` reclaim policy and are tied to the
Vaio. Deleting a claim or losing that disk can lose the associated data.

### 4. LiteLLM lane

The LiteLLM design is a reasonable candidate for the main hybrid gateway, but
it is not deployable safely yet.

Blockers and mismatches:

- The Kustomization includes a real Secret resource containing `REPLACE_ME`.
- The cloud-egress NetworkPolicy selects Kubernetes namespaces rather than
  public Internet destinations, so OpenRouter/NVIDIA traffic would be blocked.
- Ingress only permits callers in the `gateway` namespace, while the runbook
  promises cluster-wide use.
- `local-gemma` is seeded, but the policy only permits egress to local Qwen.
- Local fallbacks point to an Ollama Deployment that is normally scaled to zero;
  LiteLLM does not wake it.
- The model-seed Job is included in the main Kustomization even though the
  runbook describes it as an explicit first-boot action.
- The `main-stable` image tag is mutable.
- Prometheus is enabled in configuration, but these manifests do not declare a
  ServiceMonitor or PodMonitor.
- Budgets are described as a feature, but no virtual-key or budget policy has
  been designed yet.

### 5. Experimental Go proxy

The Go proxy is useful as a learning lane, but it must not be placed on the
production path in its current state.

Critical defects:

- Its Dockerfile omits `config.go` and `go.sum`, so the image cannot build from
  the supplied context.
- Its upstream HTTP client is never initialized, so the first proxied request
  would panic.
- The admin API is unauthenticated unless `ADMIN_KEY` is set, but the Deployment
  does not set it.
- Admin configuration accepts an arbitrary upstream URL and arbitrary
  environment-variable name for the bearer key. Combined with an unauthenticated
  admin endpoint, this could disclose another pod credential to an attacker.
- It references `pi-mix-redis` and `pi-mix-pg` Secrets in `gateway`, although
  those Secrets currently exist only in `database` and cannot be referenced
  across namespaces.
- It applies in-memory configuration and returns success even when persistence
  fails.
- Redis always wins during boot, even if PostgreSQL contains a newer durable
  version.
- Store-loaded configuration is not validated before activation.
- Its `/v1/models` response is not fully OpenAI-compatible.
- It has no client authentication, rate limiting, budgets, or metrics.

### 6. Reporting and OpenCode drift

- The active direct reporter exists only as a live workload and node-local
  image; its source survives only in Git history.
- The legacy OpenCode reporter is suspended and has five retained failed manual
  Jobs. Their pods/logs are gone, so the original failure details are no longer
  recoverable.
- The OpenCode runbook says seven stages, but its prompt ConfigMap contains
  eight entries (`03-network` and `03-cudy` both exist).
- The CronJob waits a fixed 30 seconds instead of polling model readiness.
- The EXIT trap contains malformed JSON quoting for the scale-down request.
- The Agent UI still creates Jobs from the legacy OpenCode CronJob.

### 7. Security and exposure

- Agent UI is unauthenticated on NodePort `30080` and carries cluster-wide
  permission to create/delete Jobs plus permission to change Signal bot config.
- Signal API has no NetworkPolicy and exposes an unauthenticated send API to
  every pod in the cluster.
- A personal phone number is stored in an untracked ConfigMap/Deployment.
- The OpenCode manifest contains a known placeholder password and serves Basic
  authentication over plain HTTP.
- Several workloads use mutable `latest`, `main-stable`, or local-only images.
- The proposed gateway has no clear client identity or authorization model.

### 8. Cluster/platform concerns

- `the-bear` runs K3s `v1.35.4+k3s1` while the Vaio agent runs
  `v1.36.4+k3s1`. An agent should not be newer than its server.
- Both nodes had rebooted roughly 90 minutes before the audit.
- The Pi was using about 69% of memory and 73% of its root filesystem.
- The Vaio had ample current headroom, but every local LLM component depends on
  that one node.

## Proposed target architecture

```text
Clients
  |-- CLI / applications
  |-- Signal bot
  |-- future agents and automations
  v
Hybrid LLM Gateway (one stable OpenAI-compatible endpoint)
  |-- policy: privacy, model aliases, budgets, retries, observability
  |
  |-- Local lane  -> Ollama on vaio-server
  |                  managed wake/idle lifecycle
  |
  |-- Cloud lane  -> OpenRouter
  |              -> NVIDIA NIM
  |              -> future providers
  |
  `-- configuration and credentials
       |-- sealed Kubernetes Secrets
       `-- declarative routing policy under version control
```

Recommended role split:

- **LiteLLM:** supported gateway and normal client endpoint for the current
  local-only milestone.
- **Ollama:** local inference runtime, not a routing/control plane.
- **One lifecycle controller:** owns wake, readiness, reference/lease tracking,
  idle timeout, and scale-down for local models.
- **goproxy:** isolated learning project until its security and correctness bar
  matches the main gateway.
- **OpenCode:** optional client/agent UI, not the owner of model lifecycle and
  not a second gateway.

## Routing and privacy policy to design

Model selection should be explicit and predictable. Initial logical aliases
could be:

| Alias | Intended behavior |
|---|---|
| `local-private` | Local-only; never sends data outside the lab |
| `local-fast` | Small local model for short/cheap tasks |
| `cloud-free` | OpenRouter free pool; experimental and rate-limited |
| `cloud-nvidia` | Selected NVIDIA NIM model |
| `hybrid-general` | Preferred cloud route with an intentional local fallback |
| `hybrid-private` | Local route only unless a caller explicitly permits cloud |

Before implementation, decide:

- [ ] Whether cloud fallback may ever happen automatically for lab/sensor data.
- [ ] Whether every request must carry a privacy classification.
- [ ] Which clients may use free cloud routes versus paid routes.
- [ ] Daily/monthly request or spend limits per client.
- [ ] Whether OpenRouter ZDR/provider-policy filtering is mandatory.
- [ ] Which model capabilities must be stable: tools, JSON output, vision,
  context length, and streaming.
- [ ] Expected behavior when a local model is asleep: wait, use cloud, or fail.

## Implementation roadmap

### Phase 0 — Freeze automation and preserve evidence

- [x] Complete the reporter suspension milestone.
- [x] Export non-secret live workload definitions for comparison.
- [x] Record the active local image names/digests before cleanup.
- [x] Inventory Ollama models currently stored on the Vaio PVC.
- [x] Capture storage paths, sizes, and backup requirements.
- [ ] Do not delete old Jobs, ConfigMaps, or PVCs until ownership is understood.

Exit condition: no automated reporter changes model state, and current evidence
is preserved.

### Phase 1 — Establish source control

- [x] Decide whether `llm/` and `openrouter/` become one repository or two.
- [ ] Add a remote and backup for every retained repository.
- [x] Review and commit or deliberately discard the untracked integrations tree.
- [x] Restore retained source for any live workload, or retire the workload.
- [x] Add `.gitignore`, formatting, test, and manifest-validation rules.
- [x] Choose one deployment owner: Argo CD/GitOps or a documented manual flow.
- [x] Add environment/status documentation without committing credentials or PII.

Exit condition: the desired cluster state can be reviewed and reconstructed
from version control.

### Phase 2 — Simplify local inference

- [ ] Inventory installed models and benchmark memory, latency, and quality.
- [x] Decide between one shared Ollama server and intentionally isolated model
  Deployments.
- [x] Add resources, probes, image pins, and security contexts.
- [x] Define the maximum number of simultaneous local models.
- [ ] Implement one safe wake/idle controller with readiness polling.
- [x] Remove direct Deployment scaling from active clients.
- [ ] Define PVC backup and recovery behavior.

Exit condition: local models are reachable through a stable interface, survive
normal restarts, and cannot be accidentally scaled down by competing clients.

### Phase 3 — Build the hybrid gateway

- [x] Select and pin a tested LiteLLM version.
- [x] Remove the placeholder Secret from the deployable Kustomization.
- [ ] Create namespace-local database credentials with least privilege.
- [x] Correct local-only ingress and egress NetworkPolicies.
- [x] Require the gateway master key for API clients.
- [x] Implement the initial local-only aliases and privacy boundary.
- [ ] Connect local routes to the lifecycle controller.
- [ ] Configure retries, timeouts, provider cooldowns, and fallback rules.
- [ ] Add budgets/rate limits before enabling broad cloud access.
- [ ] Add Prometheus monitoring and useful alerts.
- [ ] Test local-only, cloud-only, hybrid fallback, provider failure, local wake,
  and credential-rotation scenarios.

Exit condition: one authenticated endpoint can intentionally route to local,
OpenRouter, or NVIDIA backends and is observable under failure.

### Phase 4 — Reintroduce clients deliberately

- [ ] Point Signal bot at the gateway instead of scaling Ollama itself.
- [ ] Decide whether OpenCode remains useful and point it at the gateway.
- [ ] Replace or secure Agent UI; remove obsolete reporter controls.
- [ ] Reassess reporting as a separate product only after the LLM platform is
  stable.
- [ ] If reporting returns, give it one owner, bounded permissions, explicit
  data/privacy routing, and tests.

Exit condition: clients consume the gateway without owning infrastructure
lifecycle.

### Phase 5 — Retire legacy state

- [ ] Remove obsolete CronJobs, RBAC, failed Jobs, and unused Services.
- [ ] Prune orphaned generated ConfigMaps safely.
- [ ] Remove unused model Deployments only after confirming PVC contents.
- [ ] Remove local-only images whose source is no longer retained.
- [ ] Rotate any credential or personal identifier that was exposed in tracked
  or untracked configuration.
- [ ] Verify that a clean reconciliation produces the intended cluster state.

Exit condition: every live object has an owner, purpose, source file, and
recovery path.

## Verification checklist

The cleaned platform is not complete until all of these pass:

- [ ] Both nodes use a supported K3s version relationship.
- [ ] Reporter CronJobs are suspended or removed.
- [ ] No client directly patches Ollama replicas.
- [ ] A local-private request cannot egress to the Internet.
- [ ] A cloud request cannot access unrelated cluster credentials or services.
- [ ] Gateway admin APIs require authentication and are narrowly reachable.
- [ ] Local fallback wakes the required model and waits for readiness.
- [ ] Concurrent local requests cannot cause premature scale-down.
- [ ] Provider failure follows the documented fallback order.
- [ ] Budgets and rate limits fail closed.
- [ ] Metrics show request count, latency, provider, model, failures, fallbacks,
  and local wake duration without recording sensitive prompt content.
- [ ] Rebooting either node produces understood behavior.
- [ ] The deployment can be recreated from version control and sealed secrets.

## Open questions

- Should `llm/` and `openrouter/` be consolidated into a single platform repo?
- Is LiteLLM definitely the supported gateway, or should alternatives be
  evaluated before committing to it?
- Should local models stay scaled to zero, or should one small model remain warm?
- Which installed local models are actually worth retaining after benchmarks?
- Is automatic cloud fallback acceptable, or should callers explicitly opt in?
- Which data classes are never allowed to leave the lab?
- What authentication boundary will LabOps use before it is exposed: a
  port-forward-only MVP or an authenticated Ingress/identity provider?
- Is the Go proxy primarily a learning exercise or intended to become a supported
  component eventually?
- Does OpenCode provide enough value to keep running continuously?
- What backup target should hold the model cache, OpenCode state, and gateway
  configuration?

## Change log

- 2026-09-15: Initial document created from the read-only repository and live
  cluster audit. Recorded the hybrid local/cloud goal and the decision to stop
  reporter CronJobs.
- 2026-09-16: Completed the freeze, canonical local Ollama deployment, local
  LiteLLM gateway, Signal migration, Agent UI trigger removal, source
  consolidation, and validation checkpoint. Cloud routing remains gated.
- 2026-09-16: Deployed the first read-only LabOps Control Plane in parallel
  with the legacy Agent UI; credential and mutating workflows remain gated.
- 2026-09-16: Enabled K3s Secret encryption at rest on `the-bear`, re-encrypted
  existing Secrets, verified both nodes and LabOps health, and retained a
  root-only pre-change datastore recovery snapshot. LabOps still has no Secret
  RBAC; credential rotation remains gated on the durable Sealed Secret/external
  provider decision and operator authentication.
- 2026-09-16: Removed client-side-apply annotations from all 37 Secret objects
  without changing data. Service-specific credential rotation remains a
  separate, outage-aware task.
- 2026-09-16: Closed the legacy Agent UI NodePort and retained its Deployment
  behind ClusterIP as a rollback fallback; LabOps is now the supported operator
  surface.
