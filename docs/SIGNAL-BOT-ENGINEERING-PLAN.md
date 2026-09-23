# Signal Bot and LabOps Engineering Plan

Last updated: 2026-09-21

Status: **Phase 1 deployed; later reliability and operations phases in progress**

Owners: lab operator + Signal bot/LabOps maintainers
Related policy: [`GOVERNANCE-POLICY-2026-09-16.md`](GOVERNANCE-POLICY-2026-09-16.md)

## Purpose

This is the working source of truth for making the Signal bot reliable,
configurable, observable, and pleasant to operate from LabOps. It records the
problem, accepted requirements, design decisions, implementation phases,
acceptance criteria, and remaining questions.

The goal is not merely to add more fields. LabOps must become the supported
operations surface for the bot: normal operational changes should be validated,
audited, applied without editing YAML, and consumed without restarting the bot.

## Status legend

- `[x]` Complete and verified.
- `[~]` In progress.
- `[ ]` Planned.
- `DECISION` needs an explicit design choice before implementation.
- `BLOCKED` cannot proceed until the stated dependency is resolved.

## Accepted requirements

- [x] The Signal account and allowed-sender list can be changed from LabOps.
- [x] Signal behavior settings already use a hot-read ConfigMap and normally do
  not require a bot restart.
- [x] Ordinary chat uses a lightweight direct chat-completions path. It
  must not pay the latency and context cost of a full coding-agent prompt.
- [x] OpenCode remains available only through an explicit agent command, such
  as `/agent`, when the operator enables agent mode.
- [x] Response token limits are editable in LabOps and enforced on the actual
  inference request.
- [x] Timeouts are editable in LabOps, separated by operation instead of one
  ambiguous global timeout.
- [~] Conversation history, queueing, reply handling, knowledge injection,
  privacy, and error behavior expose useful safe controls in LabOps.
- [~] Provider credential state and LiteLLM failure/cooldown controls are
  visible in LabOps; the full provider state machine and timeline remain.
- [ ] Breaker rules can use failures, provider spend/expiry information,
  locally counted requests/tokens, and time schedules.
- [~] Invalid or expired cloud credentials use the explicitly configured local
  fallback. Immediate auth classification and durable breaker state remain to
  stop every repeated cloud attempt deterministically.
- [x] Raw agent/tool JSON is not sent to a normal Signal chat unless an
  explicit diagnostic policy allows it.
- [~] Mutations require validation and a reason and create audit entries;
  secrets remain write-only/masked. Client-supplied optimistic version checks
  are still required.
- [x] No new PostgreSQL server or database will be created for this work. New
  durable records use the existing `appdb` database, with additive migrations
  and a verified backup before migration.

## Current implementation progress

The first source implementation milestone was deployed on 2026-09-21:

- [x] Ordinary chat now has a direct authenticated LiteLLM backend.
- [x] Historical `backend: opencode` values migrate to direct gateway chat at
  runtime instead of restoring the oversized agent path.
- [x] OpenCode is reachable only through the configurable explicit `/agent`
  command and has an independent timeout, route, and output policy.
- [x] Normal JSON/protocol output is blocked; explicit agent output can extract
  recognized user-facing text without forwarding the raw envelope.
- [x] Response tokens, temperature, chat/agent/send/knowledge timeouts, input
  size, history retention/character budget, knowledge limits, and reply
  chunk/flood limits are validated hot settings in LabOps.
- [x] A dedicated LiteLLM virtual-key bootstrap and hot Secret watcher avoid
  giving the Signal bot the gateway master key or requiring a bot restart. The
  key follows hot alias selections but is restricted to chat/model-discovery
  routes rather than LiteLLM management APIs.
- [x] LiteLLM deployment cooldown settings are configurable in LabOps. Changes
  limited to breaker settings use `/config/update` and update the durable
  ConfigMap without a Deployment rollout; alias/model changes remain a
  controlled rollout.
- [x] Unit/type tests pass locally for the implemented paths (90 Python
  integration tests, Go tests/vet, TypeScript check, and production UI build).
- [x] The Signal and LabOps manifests passed server-side dry-run and were
  applied. Both Deployments are ready with zero new-container restarts.
- [x] A LabOps token-limit change and restoration were observed by the bot as
  runtime revisions 2 and 3 while the Deployment generation, rollout revision,
  pod name, and pod UID remained unchanged.
- [x] A completion from inside the Signal bot pod used its restricted virtual
  key and the `hybrid-general` alias. With OpenRouter reporting the key as
  invalid, LiteLLM returned a plain `OK` completion from
  `ollama/qwen2.5-coder:1.5b`, proving the configured local fallback path.
- [ ] Re-run the final inbound Signal check from the linked Signal client. An
  API-originated self-message does not echo into signal-cli's own receive
  WebSocket, so it is not a valid substitute for this external-hop test.

## What failed and why

The recent failure was a chain, not one isolated bug:

1. The configured OpenRouter credential expired and the cloud attempt failed.
2. Ordinary Signal chat was sent through OpenCode, which constructed an agent
   request of roughly 7,591 prompt tokens even for a simple message.
3. The local fallback model was a small CPU-hosted model with an effective
   context limit around 2,050 tokens for that request and slow prompt ingestion.
4. The request reached the 300-second timeout before the oversized prompt was
   processed, producing the generic “couldn't answer” reply.
5. When a reply did arrive, the bot forwarded OpenCode's structured agent JSON
   as if it were normal conversational text.

Changing only a timeout or model would hide part of this problem. The correct
fix is to separate normal conversation from agent execution, then add bounded
requests, output validation, and a breaker around the cloud route.

## Design principles

1. **Cloud-first is a deliberate route, not a hidden default.** The Signal bot
   uses the operator-selected gateway alias. If that alias is cloud-first with
   an explicitly enabled local fallback, the UI must show both facts.
2. **Local fallback is policy, not an accident.** It runs only where the alias'
   data class and fallback settings allow it. Class A remains local-only.
3. **Hot configuration and runtime state are different things.** Desired
   settings are durable and audited; breaker counters and leases are fast,
   expiring runtime state.
4. **One component owns each decision.** Provider availability and provider
   fallback belong to the gateway. Signal-specific conversation and usage
   limits belong to the bot.
5. **Bound every resource.** Prompt size, output size, history, queue depth,
   concurrency, retries, and elapsed time all need explicit limits.
6. **Report what is known.** Provider-reported spend is labeled as spend. A
   locally counted request budget is labeled as local, never as an official
   provider quota.
7. **Safe failure is a feature.** Invalid live config keeps the last-known-good
   config, records an error, and does not partially apply.

## Target request paths

### Normal conversation

```text
Signal message
  -> authorization / deduplication / local commands
  -> bounded history + optional knowledge context
  -> direct OpenAI-compatible request to LiteLLM
  -> gateway route and provider circuit breaker
  -> selected cloud provider or explicitly configured fallback
  -> output validation / safe text extraction / chunked Signal reply
```

This path must not create an OpenCode session or include OpenCode's agent/tool
catalog. A short chat should result in a short prompt.

### Explicit agent request

```text
/agent <task>
  -> agent permission and input checks
  -> OpenCode session using the selected gateway alias
  -> agent-specific timeout and output limit
  -> structured-output validation
  -> concise user-facing result or trace reference
```

Agent mode is separately switchable and has stricter limits because it is more
expensive and can invoke tools. `/agent` must appear in `/help` only when it is
enabled.

### Local commands

`/help`, `/status`, `/reset`, and future administrative commands do not call an
LLM and therefore do not consume provider requests or tokens. `/status` should
show the selected alias, route status, breaker state, and queue depth without
showing credentials or private message content.

## Configuration ownership and storage

| Data | Owner | Durable source | Hot/runtime source | Apply behavior |
|---|---|---|---|---|
| Signal behavior and limits | Signal bot | Existing `appdb.gateway_config` scope `signal-bot` | Existing ConfigMap watched by the bot | Hot, target <= 10 seconds |
| Gateway aliases/fallback | LiteLLM gateway | Existing `appdb.gateway_config` scope `litellm` | Rendered gateway config | Reload if supported; otherwise controlled rollout, clearly labeled |
| Provider-breaker policy | Gateway | New catalog scope in existing `gateway_config` | Redis policy cache | Hot |
| Signal usage policy | Signal bot | `signal-bot` config document | ConfigMap/Redis | Hot |
| Breaker state/counters | Gateway | Periodic aggregate/event records in existing `appdb` | Redis atomic counters and expiring keys | Immediate |
| Audit history | LabOps | Existing append-only `appdb.audit_log` | Not applicable | Transactional |
| Provider credentials | Consuming workload | Kubernetes Secret | Mounted/env/provider credential object | Hot where supported |

No second PostgreSQL deployment or database is justified. `appdb` already
provides the durable runtime configuration and audit boundary. Schema changes
must be additive (`CREATE TABLE IF NOT EXISTS`, indexes created safely), backed
up first, and tested against a restored copy. Redis remains disposable: loss of
Redis may lose short-term counters, but it must not lose policy or audit data.

## LabOps information architecture

The Signal area should become a dedicated operations workspace instead of one
long generated form.

### 1. Overview

- Bot health, Signal connection, active account masked to the final digits.
- Active gateway alias and its primary/fallback lanes.
- Current breaker state: `Closed`, `Open`, or `Half-open`.
- Last successful reply, last error category, latency, and queue depth.
- Effective configuration version, source, and last-applied time.
- A “why is this route active?” explanation assembled from current policy.

### 2. Identity and access

- Existing account replacement/authentication workflow.
- Existing allowed-sender table with labels, enable/disable, validation, and
  safe deletion.
- Self-talk toggle and loop-protection status.
- A staged workflow: validate draft -> show diff -> apply -> verify receive.

### 3. Conversation and behavior

- System prompt with character count and restore-default action.
- Single-turn or per-sender multi-turn mode.
- Default gateway model alias.
- Default data-class/egress warning derived from the selected alias.
- Temperature and response length.
- Direct-answer and knowledge-context controls.

### 4. Limits and timeouts

- Output token limit.
- Input character limit.
- History limits.
- Chat, agent, knowledge, queue-wait, and Signal-send timeouts.
- Queue capacity and concurrency.
- Clear units, minimum/maximum values, and recommended defaults.

### 5. Memory and history

- Enable/disable history.
- Maximum turns, characters, and age.
- Per-sender isolation is mandatory and not editable.
- Reset history for one sender or all senders as explicit audited actions.
- Optionally summarize older history in a later phase; never silently do so.

### 6. Agent mode

- Enable agent mode and configure its command prefix.
- Agent gateway alias, timeout, output limit, and allowed tools/profile.
- Structured-output handling policy.
- Separate counters so agent use is not confused with ordinary chat.

### 7. Reliability and circuit breaker

- Provider-wide gateway breaker policy and state.
- Signal-specific daily request/token budget and state.
- Manual open, half-open probe, close/reset, and disable-until actions.
- Each action requires confirmation and a reason.
- State timeline: trigger, action, fallback decision, probe, recovery.

### 8. Privacy and auditing

- Content auditing defaults off.
- Metadata auditing and retention.
- Visible warning before enabling raw content logs.
- Never show a provider key, raw Authorization header, phone number in metrics,
  or full prompt in diagnostics.

### 9. Diagnostics

- Last-known-good vs desired config and any validation error.
- Connectivity checks for Signal, gateway, Redis, and PostgreSQL.
- Provider credential validation that states whether it consumes inference.
- A chat smoke test using synthetic content and a visible “may consume one
  provider request” confirmation.
- Downloadable redacted support bundle.

### UI/UX rules

- Show a basic view first and place risky/specialized settings under Advanced.
- Dependency-aware fields are disabled with a reason, not merely hidden.
- Presets such as “Balanced chat”, “Cloud-first with local fallback”, and
  “Local-only/private” fill a draft and show the exact diff; they never apply
  silently.
- Every form shows current value, proposed value, unit, permitted range,
  recommended value, source, and apply mode.
- “Save” validates only. “Apply” shows a diff, requests a reason, writes the
  audited change, waits for acknowledgement, and verifies the effective value.
- Dangerous actions are visually distinct and reversible where possible.
- Dates are stored/evaluated in UTC and displayed with both UTC and the UI's
  selected timezone (initially `Africa/Tripoli`).

## Proposed Signal settings schema

These defaults are proposals to be confirmed by measurements. Existing values
remain in effect until their migration is implemented and tested.

### Routing and behavior

| Key | Proposed default | Valid values/range | Notes |
|---|---:|---|---|
| `chat-backend` | `gateway-direct` | `gateway-direct` | Ordinary chat path; replaces agent-as-chat behavior. |
| `gateway-model` | `hybrid-general` | Existing gateway alias | Does not mean local by default; route is whatever the alias explicitly declares. |
| `system-prompt` | Current prompt | 1-4,000 chars | Never interpolate credentials or sender metadata. |
| `temperature` | `0.2` | 0.0-2.0 | Forwarded consistently to direct chat. |
| `response-max-tokens` | `256` | 16-2,048 | Hard output cap on every normal chat request. |
| `structured-output-policy` | `block` | `block`, `extract-text`, `allow` | `allow` belongs in Advanced and must warn about raw JSON. |
| `direct-answers-enabled` | `true` | boolean | Commands/simple supported queries avoid inference. |
| `self-talk` | Current setting | boolean | Loop protection remains mandatory. |

### History and context

| Key | Proposed default | Valid values/range | Notes |
|---|---:|---|---|
| `mode` | Current setting | `single`, `multi` | `multi` means isolated history per hashed sender. |
| `history-max-turns` | `8` | 0-50 | Replaces ambiguous message counting with full user/assistant turns. |
| `history-max-chars` | `12,000` | 0-100,000 | Deterministic cap before tokenization; lower cap wins. |
| `history-ttl-seconds` | `86,400` | 300-2,592,000 | Redis expiry, configurable hot. |
| `reset-history-on-route-change` | `true` | boolean | Prevents incompatible context from leaking across route/model changes. |
| `knowledge-enabled` | `true` | boolean | Enables current report/IoT context injection. |
| `knowledge-report-limit` | `2` | 1-10 | Existing environment setting moved into hot config. |
| `knowledge-max-chars` | `5,000` | 1,024-20,000 | Existing environment setting moved into hot config. |

### Timeouts, queueing, and delivery

| Key | Proposed default | Valid values/range | Notes |
|---|---:|---|---|
| `chat-timeout-seconds` | `90` | 10-600 | Total direct-chat deadline, including gateway time. |
| `agent-timeout-seconds` | `600` | 30-1,800 | Separate because agent tasks are intentionally slower. |
| `knowledge-timeout-seconds` | `10` | 1-60 | Bounds context retrieval independently. |
| `queue-wait-timeout-seconds` | `30` | 1-300 | Rejects stale queued work before inference starts. |
| `signal-send-timeout-seconds` | `15` | 3-60 | Bounds only reply delivery. |
| `max-input-chars` | `4,000` | 256-20,000 | Existing environment setting moved into hot config. |
| `message-queue-size` | `32` | 1-256 | Existing environment setting moved into hot config. |
| `max-concurrent-requests` | `1` | 1-8 | Start at one for the CPU local lane; validate against route capacity. |
| `max-reply-chars-per-message` | `1,999` | 500-1,999 | Signal reply chunk size. |
| `max-reply-chunks` | `4` | 1-20 | Prevents accidental reply floods. |

`http-timeout` must not remain a catch-all. Network metadata, knowledge,
inference, agent execution, and Signal send operations have different failure
and retry semantics.

### Agent controls

| Key | Proposed default | Valid values/range | Notes |
|---|---:|---|---|
| `agent-enabled` | `true` | boolean | Explicit access, not the normal path. |
| `agent-command` | `/agent` | slash command | Validated and reserved from built-in commands. |
| `agent-gateway-model` | `hybrid-general` | Existing gateway alias | Can differ from chat route. |
| `agent-max-output-chars` | `8,000` | 500-50,000 | Bounded before Signal chunking. |
| `agent-structured-output-policy` | `extract-text` | `block`, `extract-text`, `allow` | Raw protocol payload remains opt-in. |
| `agent-tools-profile` | `read-only` | named allowlisted profile | Tool profile definitions remain reviewed code/policy. |

## Circuit-breaker design

### Scope and ownership

Two related controls are shown together but enforced at different layers:

1. **Gateway/provider breaker** — one state per provider or provider credential.
   It sees authentication, rate-limit, timeout, and provider response failures
   and decides whether a cloud lane may be attempted.
2. **Signal usage guard** — one state per Signal client/alias. It enforces the
   bot's own daily request and token allocation before calling the gateway.

The Signal bot must not maintain a second copy of provider health. It consumes
the gateway's decision and reports the resulting route.

### State machine

| State | Meaning | Behavior |
|---|---|---|
| `CLOSED` | Provider is allowed | Requests flow; failures and usage are counted. |
| `OPEN` | A policy rule tripped | Skip the provider immediately; use only an explicitly allowed fallback or fail closed. |
| `HALF_OPEN` | Recovery test is allowed | Permit a tightly limited probe; success may close, failure reopens. |
| `DISABLED` | Operator/policy disabled route | No automatic probes until the disable condition ends or an operator changes it. |

### Trip rules

Rules are individually switchable. Multiple enabled rules use **OR** semantics
by default: any hard safety or budget condition opens the breaker. The UI must
preview this logic in plain language.

| Rule | Signal source | Proposed behavior |
|---|---|---|
| Invalid/expired key | HTTP 401/403, known credential expiry | Open immediately; do not retry the same key. |
| Payment/credit failure | HTTP 402 or provider-equivalent | Open immediately. |
| Rate limited | HTTP 429 + `Retry-After` | Open until retry time; bounded jitter, no request storm. |
| Consecutive failures | Gateway observations | Open after configurable failures within a configurable window. |
| Failure percentage | Gateway observations | Optional; require a minimum sample size. |
| Slow/timeouts | Gateway observations | Optional threshold within a rolling window. |
| Minimum spend remaining | OpenRouter `/api/v1/key` | Open when provider-reported USD `limit_remaining` is <= threshold. |
| Maximum daily/monthly spend | Provider metadata + local ledger | Open at configured USD budget. |
| Signal requests per UTC day | Local atomic counter | Block Signal cloud attempts at the configured count. |
| Signal tokens per UTC day | Usage returned by completions | Block at prompt, completion, or total-token allocation. |
| Disable at/after date | Local policy clock | Open/disable at an absolute UTC timestamp. |
| Allowed days/hours | Local policy schedule | Skip cloud outside the configured window. |
| Manual | Operator action | Open until manually closed or an optional expiry. |

### OpenRouter capability boundary

OpenRouter's current-key endpoint reports key metadata including spend limit,
spend remaining, usage periods, reset period, and expiry. Its `limit_remaining`
is remaining **spend in USD**, not remaining requests. The free-tier daily
request allowance is documented in pricing, but the key endpoint does not
provide an authoritative “requests remaining today” field.

Therefore LabOps will expose two clearly labeled groups:

- **Provider reported:** spending limit/remaining, usage by period, key expiry,
  reset policy, last checked time, and whether the value is stale.
- **Locally measured/enforced:** cloud attempts, successful requests, failures,
  prompt/completion/total tokens, and configured remaining allocation.

The local daily counter resets at midnight UTC. It is the cluster's own budget,
not a claim about OpenRouter's exact free-tier counter. Token counts use the
provider/gateway response when available and are marked estimated only when a
documented fallback estimator is used.

Provider metadata checks are non-inference API calls: they should not consume a
chat-completion request or model tokens. They can still be rate limited, so they
are cached and polled conservatively. A synthetic inference probe does consume
a model request and must be labeled before the operator runs it.

The OpenRouter credits endpoint and key-create/update APIs require a management
key. A management key is **not required for the first implementation**, is
never used for inference, and must not be stored unless the operator later opts
into automated provider-key administration.

Official references:

- [OpenRouter current-key metadata](https://openrouter.ai/docs/api/api-reference/api-keys/get-current-key)
- [OpenRouter generation usage](https://openrouter.ai/docs/api/api-reference/generations/get-generation)
- [OpenRouter credits](https://openrouter.ai/docs/api/api-reference/credits/get-credits)
- [OpenRouter key creation](https://openrouter.ai/docs/api/api-reference/api-keys/create-keys)
- [OpenRouter key updates](https://openrouter.ai/docs/api/api-reference/api-keys/update-keys)
- [OpenRouter pricing and free-tier request limits](https://openrouter.ai/pricing)

### Recovery rules

- Credential rotation performs a non-inference metadata validation. A valid new
  checksum can move an authentication-open breaker to `HALF_OPEN` immediately.
- Rate-limit breakers wait for `Retry-After` or the configured open duration.
- Budget breakers close only after their reset boundary or an audited budget
  change; an ordinary successful probe must not bypass a budget.
- Health breakers allow one configurable half-open inference probe at a time.
- A configurable number of successful probes closes the breaker.
- Manual-open state requires manual close unless it was created with an expiry.
- Every transition stores cause, scope, timestamp, effective action, config
  version, and a redacted error reference.

### Suggested breaker policy fields

| Field | Proposed default | Notes |
|---|---:|---|
| `enabled` | `true` | Master breaker switch; disabling requires warning/reason. |
| `trip-on-auth-error` | `true` | Mandatory in Basic view. |
| `trip-on-payment-error` | `true` | Mandatory in Basic view. |
| `failure-threshold` | `3` | Within `failure-window-seconds`. |
| `failure-window-seconds` | `300` | Rolling observation window. |
| `open-duration-seconds` | `900` | Health failures only; provider hints override when longer. |
| `half-open-max-probes` | `1` | Prevents a thundering herd. |
| `successes-to-close` | `1` | Increase for unstable providers. |
| `min-spend-remaining-usd` | unset | Provider-reported OpenRouter value. |
| `max-signal-cloud-requests-daily` | unset | Locally enforced; e.g. 45 can reserve headroom below a 50-request plan. |
| `max-signal-total-tokens-daily` | unset | Locally enforced. |
| `disable-after` | unset | Absolute UTC timestamp. |
| `allowed-schedule` | always | Optional weekday/time windows. |
| `open-action` | alias policy | Explicit fallback if allowed, otherwise fail closed. |

## Persistence and migration plan

### Existing data reused

- `appdb.gateway_config`: desired JSON policy documents and their versions.
- `appdb.audit_log`: append-only change audit.
- Redis `pi-mix:gateway:config:*`: hot configuration cache.
- Existing Signal Redis keys: bounded per-sender history and event metadata.

### Additive records proposed

- `usage_ledger_hourly`: aggregate scope/provider/alias request, failure, token,
  and spend counts. No prompt or reply bodies.
- `breaker_event`: durable transition timeline and redacted reason/reference.
- Redis expiring counters for the live UTC day/window and a short breaker state
  document with compare-and-set/version semantics.

The policy document itself can remain a new `gateway_config` scope, avoiding a
new relational policy table. Exact SQL belongs in a reviewed migration after
the event/ledger query patterns are finalized.

Migration procedure:

- [ ] Inventory table sizes, extensions, roles, grants, and current migration
  ownership in `appdb`.
- [ ] Verify a fresh off-node PostgreSQL backup and perform a restore test.
- [ ] Write an additive, idempotent migration and its rollback procedure.
- [ ] Run it against a restored/test copy and exercise LabOps with old and new
  schemas.
- [ ] Apply during a recorded maintenance window; do not delete or rewrite
  existing `gateway_config` or `audit_log` data.
- [ ] Verify row counts, grants, indexes, application health, and backups.

## Observability

Metrics must use bounded labels; phone numbers, message text, prompts, error
bodies, and keys are prohibited labels.

Add at minimum:

- Received, denied, deduplicated, queued, dropped, answered, and failed messages.
- Direct-chat vs agent requests.
- Gateway attempts by alias/provider/result.
- Cloud attempts skipped by breaker or Signal budget.
- Fallback activations and fail-closed results.
- Breaker transitions and current state.
- Prompt, completion, and total token counters when reported.
- Queue wait, knowledge retrieval, gateway, agent, and end-to-end latency.
- Timeout count by stage.
- History/context characters and turns supplied, as histograms—not content.
- Last successful provider-metadata refresh and metadata age.

LabOps should show a compact health summary and link to detailed metrics rather
than trying to become a full metrics database.

## Delivery plan

### Phase 0 — Baseline and safeguards

- [x] Record the current failure chain and design direction in this document.
- [ ] Add regression fixtures for expired-key failure, oversized agent prompt,
  raw JSON output, timeout, and fallback behavior.
- [ ] Measure current prompt size, cloud/local latency, and local throughput.
- [ ] Define an explicit SLO for normal chat before choosing final defaults.
- [ ] Confirm the Signal alias data class and explicit fallback policy.

Exit: the current defects are reproducible in tests and target behavior is
unambiguous.

### Phase 1 — Correct the execution path

- [x] Add a direct LiteLLM/OpenAI-compatible chat backend.
- [x] Route ordinary messages to direct chat.
- [x] Add explicit `/agent` routing to OpenCode.
- [x] Add bounded text extraction and structured-agent-output protection.
- [x] Return categorized safe errors with a correlation/reference ID.
- [x] Preserve `/help`, `/status`, `/reset`, authorization, deduplication, and
  per-sender history behavior.
- [x] Apply and verify the direct gateway and local-fallback path on the live
  cluster. The final inbound message from a linked Signal client remains an
  operator acceptance check.

Exit: a normal greeting never creates an OpenCode session, stays within the
configured output cap, and never returns raw tool JSON.

### Phase 2 — Typed hot settings and LabOps workspace

- [~] Extend the runtime schema with the reviewed fields above.
- [~] Move useful environment-only constants into live config.
- [x] Validate the entire candidate document before activation.
- [x] Retain last-known-good config after malformed/out-of-range updates.
- [ ] Build grouped Basic/Advanced Signal settings UI with diff and reason.
- [ ] Show effective values and per-field apply mode.
- [ ] Update `/status` and diagnostics with redacted effective configuration.

Exit: response tokens, timeout layers, history, queue, knowledge, and agent
settings change from LabOps without a bot restart and are verified end to end.

### Phase 3 — Provider breaker

- [~] Define the gateway breaker policy scope and validation. LiteLLM
  failure-count/cooldown controls are implemented; usage/date rules remain.
- [ ] Implement state transitions atomically in Redis.
- [ ] Classify 401/403, 402, 429, timeouts, and 5xx results.
- [ ] Honor `Retry-After` and prevent concurrent half-open probes.
- [ ] Add OpenRouter metadata polling with cache/staleness indicators.
- [ ] Integrate gateway route selection with explicit fallback/fail-closed policy.
- [ ] Add LabOps policy editor, status card, manual actions, and event timeline.

Exit: after one expired-key failure the provider is skipped immediately until a
valid recovery condition occurs; no message waits through repeated doomed cloud
attempts.

### Phase 4 — Signal usage budgets and schedules

- [ ] Count Signal cloud attempts and reported tokens atomically.
- [ ] Enforce daily request/token allocations at UTC boundaries.
- [ ] Add absolute disable dates and weekday/time windows.
- [ ] Persist hourly aggregates and breaker events in existing `appdb`.
- [ ] Expose locally measured remaining allocation with accurate labels.
- [ ] Add threshold warnings before hard cutoff.

Exit: the configured request/token/time rule is deterministic under concurrent
requests, visible in LabOps, and survives pod restarts without losing policy.

### Phase 5 — Operational hardening

- [ ] Complete backup/restore-tested additive database migration.
- [ ] Add unit, integration, concurrency, and UI tests.
- [ ] Add synthetic non-private smoke tests for direct chat and fallback.
- [ ] Add alerts for breaker open, metadata stale, queue saturation, and SLO
  breach.
- [ ] Update runbooks and governance enforcement map.
- [ ] Deploy progressively and verify the live Signal flows from self-talk and
  a second allowed sender.

Exit: failure/recovery drills pass, dashboards explain routing, and no normal
operator task requires YAML editing or an unplanned restart.

## Acceptance criteria

### Functional

- [ ] A normal message uses direct chat and no OpenCode session/tool prompt.
- [ ] `/agent` uses OpenCode only when enabled.
- [ ] Configured response token limits reach the inference request.
- [ ] Each timeout aborts only its documented stage.
- [ ] Multi-turn history is isolated by hashed sender, expires, and obeys both
  turn and character limits.
- [ ] Raw structured agent output is blocked or text-extracted according to
  policy and is never accidentally sent as a normal reply.
- [ ] Long replies are bounded and chunked without flooding Signal.

### Reliability

- [ ] An expired key opens the provider breaker on its first classified failure.
- [ ] Subsequent requests do not attempt the expired provider while open.
- [ ] Explicit allowed fallback works; prohibited fallback fails closed.
- [ ] 429 recovery honors provider retry timing.
- [ ] Half-open allows no more than the configured concurrent probes.
- [ ] Budget and schedule boundaries are tested around midnight UTC and DST/UI
  display changes.
- [ ] Redis loss recovers policy from PostgreSQL and fails safely for unknown
  counters; the exact conservative behavior is documented.

### Operations and security

- [x] Signal ConfigMap settings use one verified hot-apply path without a
  Deployment rollout; a live token-limit change/restoration proved activation.
- [ ] Fields that genuinely require a reload/rollout are labeled before apply.
- [ ] Every change and manual breaker action has actor, reason, before/after,
  version, and timestamp.
- [ ] Optimistic concurrency rejects stale drafts.
- [ ] Secrets remain masked and never enter PostgreSQL, Redis policy documents,
  logs, metrics, or browser responses.
- [ ] Migration preserves all existing PostgreSQL data and has a tested restore.
- [ ] Diagnostic tests disclose whether they consume an inference request.

## Decisions to confirm during implementation

| ID | Decision | Recommended direction | Status |
|---|---|---|---|
| D1 | Ordinary chat execution | Direct LiteLLM chat-completions | Implemented |
| D2 | Agent access | Explicit `/agent` command only | Implemented |
| D3 | Signal default alias | Keep operator-selected `hybrid-general`; show its real primary/fallback policy | Implemented |
| D4 | Provider breaker owner | Gateway, not Signal bot | Accepted |
| D5 | Signal request/token allocation | Signal guard using local counters | Proposed |
| D6 | Persistent store | Existing `appdb`; no new DB/server | Accepted requirement |
| D7 | Runtime counters | Redis atomic state + PostgreSQL aggregates/events | Proposed |
| D8 | Management key | Do not store/use in MVP | Proposed |
| D9 | Time semantics | Evaluate/reset in UTC; display UTC + selected UI timezone | Proposed |
| D10 | Config apply failure | Keep last-known-good and surface error | Proposed |

## Out of scope for the first implementation

- Automated purchase of OpenRouter credits.
- Automated creation or mutation of provider API keys using a management key.
- Claiming an exact provider free-tier request balance when the provider does
  not expose one.
- Arbitrary OpenCode tool administration from the browser.
- Storing raw Signal messages for analytics.
- Creating another PostgreSQL deployment/database.
- Silent fallback across data-class boundaries.

## Change log

- **2026-09-24:** Fixed the missing gateway ingress permission for LabOps
  credential activation. Both gateway policy variants now admit only labeled
  LabOps pods on TCP 4000. Provider status separately reports OpenRouter key
  validity and LiteLLM activation-path reachability, and transport failures no
  longer claim that LiteLLM rejected the key. The live path reports reachable.
- **2026-09-21:** Deployed Signal direct chat and the dedicated LabOps Signal
  workspace. Verified true hot settings activation without a rollout and
  verified the invalid-OpenRouter-to-local-Ollama fallback from inside the bot
  pod. The final linked-client inbound Signal check remains manual.
- **2026-09-21:** Implemented and locally tested direct chat, explicit agent
  routing, structured-output protection, the first expanded hot settings,
  dedicated Signal virtual-key bootstrap, and hot LiteLLM failure/cooldown
  controls. Live deployment remains pending control-plane recovery.
- **2026-09-21:** Initial engineering plan created from the live Signal failure
  analysis and the requested LabOps configuration/circuit-breaker improvements.
