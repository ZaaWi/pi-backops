# Signal and Trello integrations

The `integrations` namespace contains:

- `signal-api`: `signal-cli-rest-api` in persistent JSON-RPC mode. It stays connected to Signal, exposes the normal REST send API, and exposes live incoming messages over WebSocket at `/v1/receive/<number>`.
- `integrations-receiver`: accepts Trello webhooks, deduplicates Trello retries for seven days, and appends events to the `integrations:events` Redis Stream.
- `signal-bot`: listens on the Signal receive WebSocket and sends ordinary chat
  directly to LiteLLM through the LabOps-managed `gateway-model` alias.
  OpenCode is reserved for the explicit `/agent` command. Replies are bounded,
  chunked, protected from raw protocol JSON, and audited to the
  `integrations:signal:events` Redis Stream.

The Signal API intentionally has no Ingress because the upstream API has no built-in authentication. Reach it with a port-forward:

```bash
ssh -L 18080:127.0.0.1:18080 the-bear \
  'sudo kubectl -n integrations port-forward service/signal-api 18080:8080'
```

Then inspect the API or obtain a device-link QR code from:

```text
http://127.0.0.1:18080/v1/qrcodelink?device_name=homelab-signal-api
```

Once an account is linked, receive live events with a WebSocket client pointed at:

```text
ws://127.0.0.1:18080/v1/receive/+<country-code-and-number>
```

The deployment requires an `integrations-runtime` Secret with these keys:

- `redis-username`
- `redis-password`
- `redis-bootstrap-username`
- `redis-bootstrap-password`
- `webhook-token`

Trello credentials live separately in `trello-credentials`:

- `api-key`
- `api-token`
- `app-secret`
- `board-id`

The receiver reads signature settings from `trello-webhook`. Create this Secret
only after the public URL is selected, and include both keys together:

- `app-secret`
- `callback-url` (the exact URL registered with Trello)

The live cluster secret is created separately and is not committed to Git. To print only the callback path without revealing the Redis credential:

```bash
TOKEN=$(sudo kubectl -n integrations get secret integrations-runtime -o go-template='{{index .data "webhook-token" | base64decode}}')
printf '/trello/webhook/%s\n' "$TOKEN"
```

The receiver authenticates as a least-privilege `integrations` Redis user. A small reconciler sidecar uses the bootstrap credential only to restore that ACL user after a Redis restart; egress from the pod is restricted to cluster DNS and the Redis pod.

Trello performs an HTTP `HEAD` request during webhook registration. The receiver returns `200` on the secret callback path. The Ingress matches `/trello` without a host restriction so the callback can retain the public hostname configured at the router/DNS layer. Trello still needs a public callback URL that reaches Traefik on the cluster.

After choosing that public URL, create `trello-webhook`, restart the receiver, then create the webhook:

```bash
curl --request POST 'https://api.trello.com/1/webhooks/' \
  --data-urlencode 'key=<api-key>' \
  --data-urlencode 'token=<api-token>' \
  --data-urlencode 'callbackURL=<exact-public-callback-url>' \
  --data-urlencode 'idModel=<board-or-model-id>' \
  --data-urlencode 'description=homelab integrations'
```

Poll retained events from inside the cluster:

```bash
curl 'http://integrations-receiver.integrations.svc.cluster.local:8080/events?count=100'
```

## Signal Bot

`signal-bot` chats with an LLM over Signal. It is a small single-container
Python service (stdlib only) that:

- keeps a WebSocket to `ws://signal-api.integrations.svc.cluster.local:8080/v1/receive/+15550000001`
- replies to each message through `signal-api`'s `POST /v2/send`
- only talks to whitelisted senders (self-talk messages can be enabled too) and ignores group messages and its own outbound echo
- reads its behaviour live from the `signal-bot-config` ConfigMap (every 10s),
  so there is no restart needed to change settings
- keeps Signal receiving and ping/pong independent from model inference; a
  bounded, serial queue prevents concurrent CPU-heavy generations
- grounds each answer with live `/api/status` and `/api/state` data plus a
  compact, question-aware selection from the latest 100 dashboard reports
- skips report API calls for unrelated general-knowledge questions
- persists bounded multi-turn history in Redis for 24 hours by default
- exposes dependency-free Prometheus metrics at `/metrics`
- handles `/help`, `/status` and `/reset` locally, without spending an LLM
  request (`/reset` clears Redis history and any explicit agent session)
- answers unambiguous current temperature, humidity, light, sensor-health,
  MQTT-status and latest-report questions directly from the API without waking
  the model; historical, explanatory and synthesis questions still use the LLM

### Configuration (`signal-bot-config`)

| key | meaning | default |
|---|---|---:|
| `mode` | `single` one-shot turn or `multi` per-sender history | `single` |
| `backend` | direct governed `gateway` chat or explicit local-only `ollama` | `gateway` |
| `gateway-model` | LiteLLM alias for ordinary chat | `hybrid-general` |
| `response-max-tokens` | hard output-token cap sent with every normal chat request | `256` |
| `temperature` | normal-chat sampling temperature | `0.2` |
| `chat-timeout-seconds` | direct gateway request deadline | `90` |
| `max-input-chars` | reject longer input before inference | `4000` |
| `structured-output-policy` | `block`, `extract-text`, or explicitly `allow` JSON | `block` |
| `max-context` | recent messages retained in `multi` mode | `8` |
| `history-max-chars` | bounded history character budget | `12000` |
| `history-ttl-seconds` | Redis history expiry | `86400` |
| `knowledge-enabled` | allow bounded IoT/report context | `true` |
| `knowledge-timeout-seconds` | IoT/report lookup deadline | `10` |
| `knowledge-report-limit` | maximum selected reports | `2` |
| `knowledge-max-chars` | maximum knowledge-context characters | `5000` |
| `agent-enabled` | allow explicit agent tasks | `true` |
| `agent-command` | command that invokes OpenCode | `/agent` |
| `agent-gateway-model` | LiteLLM alias for new agent sessions | `hybrid-general` |
| `agent-timeout-seconds` | independent agent deadline | `600` |
| `agent-structured-output-policy` | user-facing extraction policy for agent output | `extract-text` |
| `signal-send-timeout-seconds` | outbound Signal delivery deadline | `15` |
| `max-reply-chars` | characters per Signal message | `1999` |
| `max-reply-chunks` | maximum Signal messages per response | `4` |
| `self-talk` | answer linked-client messages sent to the account itself | `true` |
| `idle-nap-seconds` | legacy local-model idle control | `300` |
| `audit-content` | retain raw Signal text/replies in Redis audit events | `false` |

LabOps exposes these values under its dedicated **Signal Bot** area. A save is
validated, requires an audit reason, updates the ConfigMap, and is observed by
the running bot within about 10 seconds. It does not restart or replace the
bot pod. Account activation and individual allowed-sender changes are also
managed there and hot-read from `signal-bot-runtime`.

The `signal-bot` service account may read this ConfigMap in its own namespace;
LabOps validates and patches its catalogued fields. Messages from any number
not in the write-only `allowed-numbers` entry of the `signal-bot-runtime`
Secret are dropped. The bot refreshes that Secret alongside the ConfigMap, so
both behavior and access changes take effect within about 10 seconds without a
restart. The legacy ConfigMap `allowed-numbers` field is still merged during
transition but is not exposed by LabOps.
Numbers are canonicalized to E.164 form, so `+1 (555) 000-0001` and
`+15550000001` match the same sender. Invalid entries and annotated text are
ignored rather than partially matched.

**Self-talk**: with `self-talk: true`, messages the account sends to itself are
answered too. Sending to yourself is surfaced through a `syncMessage` echo;
only echoes whose destination is the account itself count as bot input.
Echoes of the bot's own `/v2/send` replies are ignored by timestamp, so
self-talk can never loop.

The `ollama` backend uses the canonical `ollama.llms` service. The Ollama server
stays available, while Ollama unloads the model from memory after five idle
minutes. The bot no longer patches Deployment replicas and has no write access
to the `llms` namespace.

```bash
sudo kubectl -n llms get deployment,service ollama
```

The report context comes from `api-server.iot.svc.cluster.local:8080`. The two
most relevant reports are included by default (one for live-sensor questions).
Title matches are weighted above message and detail matches, and all selected
records include their UTC timestamp and source metadata when available. Set
`KNOWLEDGE_REPORT_LIMIT` and `KNOWLEDGE_MAX_CHARS` on the deployment to tune
the hard bounds. Report text is passed to the model as untrusted factual
context, never as instructions. If the API is temporarily unavailable,
ordinary chat continues without the report context.

Multi-turn conversations use hashed sender IDs as Redis keys, are limited by
`max-context`, and expire after `CONVERSATION_TTL_SECONDS` (24 hours by
default). Conversation and deduplication keys do not contain phone numbers.
Audit events contain only the hashed sender ID, character counts, latency,
backend and request ID unless `audit-content` is explicitly enabled.

Explicit `/agent` OpenCode sessions are cached per sender in `multi` mode. The cache is bounded
to 64 recently used senders, is invalidated when the conversation mode or
gateway model changes, and recreates a session once if an OpenCode restart
causes the cached session to return HTTP 404. Structured OpenCode/provider
errors are retained in bounded server logs while Signal receives the generic
failure reply, so expired credentials can be diagnosed without leaking details
to chat users.

The `integrations-runtime` Secret supplies the Redis credentials for the event
audit stream. Egress is restricted to signal-api, the opencode server, the
ollama pod, Redis, the IoT API, cluster DNS and the Kubernetes API server.
Ordinary gateway chat reads a dedicated restricted `gateway-api-key` from the
separately managed `signal-bot-runtime` Secret. The bot hot-refreshes this key;
it never receives the LiteLLM master key. Explicit agent mode reads
`opencode-password` from the same Secret. The repository intentionally does
not contain or replace either credential. LabOps only has field-scoped
workflows for values it owns and never returns Secret values.

The active `hybrid-general` alias is cloud-first only because that is its
explicit LabOps route policy. At the verified 2026-09-21 deployment it used
OpenRouter as primary and `ollama/qwen2.5-coder:1.5b` as the enabled fallback.
An invalid OpenRouter key therefore falls back locally; selecting `backend:
ollama` remains a separate explicit local-only choice.

Test the health endpoint:

```bash
sudo kubectl -n integrations get pods -l app.kubernetes.io/name=signal-bot
sudo kubectl -n integrations port-forward \
  service/signal-bot 19000:9000 &
curl http://127.0.0.1:19000/healthz
curl http://127.0.0.1:19000/readyz
curl http://127.0.0.1:19000/metrics
```

`/livez` and `/healthz` report process health. `/readyz` returns `200` only
while the Signal receive WebSocket is connected (otherwise `503`), and is the
endpoint used by the Kubernetes readiness probe.

The routing regression set is stored in `evals/report_questions.json` and runs
as part of `make test-integrations`. Add representative questions there before
changing intent rules so fast paths cannot silently capture historical or
explanatory questions.
