# LabOps and LLM gateway governance policy

Status: ratified 2026-09-16 · Documented decisions, not a deployment description.

This policy governs how runtime settings and API credentials are changed in the
lab, which data may leave the lab, and which surfaces are allowed to make
changes. It replaces the conservative read-only gate from the earlier security
remediation with an explicit, audited mutation model now that LabOps becomes the
supported operator surface.

## 1. Scope

Applies to:

- The hybrid LLM gateway (`gateway/litellm`) and its model/routing configuration.
- Runtime service settings that LabOps manages for lab services
  (`signal-bot`, gateway provider endpoints, and future catalog entries).
- API credentials for providers (OpenRouter, NVIDIA NIM, Signal, and future
  service keys) stored in Kubernetes Secrets.
- Any automatic or manual decision that sends lab data to a service outside the
  cluster.

Out of scope: node OS configuration, public-internet-facing services, and data
that the lab operator copies out manually. Those follow their own procedures.

## 2. Data classes

Every model request and every setting falls into one of three classes. The
class of a request is declared by the client through the chosen alias (and,
where supported, a request field). It is never auto-detected from content.

| Class | Definition | Allowed destinations |
|---|---|---|
| **A — private/lab** | Personal, home, sensor, account, and general lab data that must not leave the cluster. | Local Ollama lane only. Never any cloud provider, never a degraded cloud fallback. |
| **B — internal** | Lab engineering/data-engineering material; safe to leave the lab **only when the caller explicitly opts in** per request. | Local lane by default; can be sent to an approved cloud provider when opted in and budgeted. |
| **C — public** | Public domain, synthetic, documentation, or otherwise benign content with no privacy expectation. | Local or cloud lanes, subject to budgets. |

Rules that hold regardless of class:

- Class **A never receives a fallback route**. If the local lane is down, the
  request fails; it is never silently rerouted.
- Class **B** can use a cloud provider only when the caller explicitly requests
  it. No automatic B→cloud substitution.
- Class **C** can reach cloud providers only when the operator has enabled that
  provider key in the runtime store (see §4).

## 3. Routing policy: no automatic fallback

- Each model alias has exactly **one configured default direction**:
  `local`, `cloud`, or `off`.
- Fallback is **off by default** at every alias. When the provider reference
  exists (`fallback`) it is surfaced as a visible field in LabOps and requires
  operator confirmation to activate for class B/C aliases.
- `local-private` (and any alias labeled class A) has fallback **locked to
  none**. Its route target is immutable local-only.
- A cloud provider reaching a spend or rate budget fails closed (§6). It never
  degrades to another provider or to local without explicit policy.

## 4. Configuration: Git bootstrap + runtime store

Two sources of truth, deliberately:

| Layer | Role | Owner |
|---|---|---|
| Git bootstrap (`gateway/litellm/config.yaml`, Kustomization) | The reviewed, versioned starting point: local-only aliases, retained on GitOps-style apply, defines what is *possible*. | Operator via review + merge |
| Runtime store (`gateway_config` + `audit_log` in `appdb`, hot values in Redis) | Current, operator-changed settings: alias direction, fallback flags, budgets, key references, service settings. | Operator via LabOps (§8) |

Rules:

- The bootstrap must remain safe on its own. A fresh apply with no runtime
  store yields a working **local-only** gateway.
- The runtime store overrides the bootstrap for the fields it manages. Field
  defaults are recorded in a schema so the UI can render every managed field.
- Every runtime change requires a **change reason** (see §7).
- If a managed field is missing from the store, the schema default applies, and
  that default must be the conservative one (local direction, no fallback, no
  budget).

## 5. API credentials

- Credentials live in Kubernetes Secrets in the namespace of the consuming
  workload, **never in Git**, never in ConfigMaps, never echoed into the UI.
- LabOps stores and reads keys **through the Kubernetes API using a scoped
  Role** that names the exact Secret(s) a workload is allowed to manage — not a
  cluster Secret reader.
- List/GET of secrets is masked: view returns a checksum and a masked preview,
  not the value. Writes are set/write-only from the operator's perspective.
- Rotation must reuse this workflow, so every rotation is an audited event.
- Referenced secrets must exist before a change that depends on them can apply.
  LabOps performs a dry-run verification and fails closed on missing keys.
- Keys marked class A (e.g. provider keys for a locked local alias) are shown
  as "set, unused" in the UI and cannot be attached to a class A alias.

## 6. Budgets, limits, and fail-closed behavior

- Daily/monthly spend budgets and request rate limits apply per client alias;
  the gateway enforces them.
- Hitting a budget or limit returns a provider error (fail closed). It does not
  retry elsewhere unless an explicit fallback was activated per §3.
- Budget fields are visible in LabOps and audited like every other setting.

## 7. Audit and change log

Every managed runtime change appends one row to `audit_log` in `appdb` and is
also emitted to the LabOps UI's recent-changes panel:

| Field | Meaning |
|---|---|
| `ts` | When the change applied |
| `actor` | Operator subject (from LabOps auth / user-set label) |
| `scope` | Which catalog item changed (`litellm`, `signal-bot`, `keys:openrouter`, …) |
| `field` | The field changed |
| `before`/`after` | Previous and new values (secrets recorded as checksums) |
| `reason` | Mandatory human-readable change reason |

- `reason` is **required**: a change without a reason is rejected.
- Audit rows are append-only. No edit or delete path exists.
- The UI shows the last 50 events; the table retains all rows. Retention is
  bounded by disk, not by time.

## 8. Who can change what

| Actor | Can change | Cannot change |
|---|---|---|
| Operator (authenticated to LabOps with the mutating profile) | Runtime settings for catalog scopes; keys for named Secrets; budgets; alias direction and explicit fallback flags (class B/C) | Class A alias routes and fallback; service Deployments/images; node-level config |
| Reviewed pipeline (Git apply) | Bootstrap manifests and Sealed Secrets | Runtime store (store is the only authority for runtime fields) |
| Automation (reporter/lifecycle) | Nothing — no mutating role | Everything above |

LabOps enforces this in two places: the Kubernetes RBAC bound to its service
account (which Secrets/ConfigMaps it may touch) and the catalog schema itself
(which fields are editable, and under what conditions the validator accepts).

## 9. LabOps change protocol

A runtime change goes through this flow before it hits the store:

1. **Load** — the form renders into the live masked values and the schema.
2. **Draft** — changing a value marks the field dirty; the UI shows the current
   schema constraint and the conservative default.
3. **Confirm** — the operator selects the change type: *Ax, Bx, or Cx* material
   change (data class of the affected traffic), supplies the mandatory reason,
   and confirms. Class A aliases show a locked route and refuse edits.
4. **Apply** — LabOps validates the draft, writes hot to Redis, writes durable
   to `appdb`, appends the audit row, then applies the target (Secret
   patch / ConfigMap patch / gateway reload). On any failure the whole change
   is rolled back and nothing is applied.
5. **Verify** — the target's health probe is checked; the UI reports success
   with the audit entry linked.

## 10. Enforcement map

| Rule | Enforced by |
|---|---|
| Local-only baseline on fresh apply | Base Kustomization + bootstrap config contain no cloud keys or egress |
| Class A never egresses | Alias route model (immutable local target) + `config.yaml` forbidden to seed a cloud route for `local-private` + NetworkPolicy blocks provider egress from the router unless a class B/C key exists |
| No automatic fallback | Schema defaults + store validation (fallback requires confirmation + class B/C) |
| Fail-closed on budget | Gateway budget/rate-limit config; no fallback retries |
| No plaintext credentials | Git pre-commit guard, Secret-only storage, masked reads |
| No unauthenticated mutation | LabOps mutating handler behind operator auth; read-only default when feature flag unset |
| Every change audited | Application-level `audit_log` write in the same transaction as the store write |

## 11. Exceptions

- Emergency rollback of a broken gateway setting is allowed without a reason
  *provided* the rule is: reverse the last applied change and append an audit
  event within 15 minutes. Doing so is itself a change type **R — rollback**
  and is always permitted.
- A node rebuild or catalog migration may require a one-off store flush. It
  must be discussed in review first and leaves the bootstrap untouched.

## 12. Review cadence

- This policy is reviewed whenever a new cloud provider, data class, or secret
  kind is introduced, and at least once per quarter.
- The enforcement map (§10) is checked against the live cluster after any
  gateway or LabOps change that alters routes, egress, or RBAC.

Proposed and ratified by the operator; catalog scopes and enforcement are
tracked in `LLM-LAB-ROADMAP.md` and the labops test suite.