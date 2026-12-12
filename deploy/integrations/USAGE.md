# Signal and Trello operations

The integration workloads run in `backops`. The
[Kustomize deployment guide](../../k8s/README.md) lists the vault Secrets
and deployment prerequisites.

## Signal

Keep the `signal-cli-data` persistent volume claim bound to its retained
volume. Wait for `signal-api` to become ready before starting or diagnosing
`signal-bot`. The API is internal. Its readiness probe uses `/v1/about`.

Use the **Signal Bot** page in LabOps to inspect the connected account, masked
senders, and current settings. When operator writes are enabled, use the
account panel to link a device with its short-lived QR code and activate the
account. Use the sender panel to authorize, pause, or remove senders. The bot
refreshes supported settings and sender records approximately every 10
seconds from the `signal-bot-config` ConfigMap and `signal-bot-runtime`
Secret.

Send `/help` from an authorized account to list available commands.
`/status`, `/sensors`, `/nodes`, and `/devices` read the LabOps status
snapshot. The bot exposes internal health at `/healthz` and Prometheus
metrics at `/metrics` on its monitoring port. If replies stop, check the
Signal API pod, active account, and sender authorization before inspecting
the bot's inference dependencies.

## Trello

To enable delivery, configure the `trello-webhook` Ingress for the public
DNS name and its trusted TLS certificate. Set `trello-callback-origin` in
[kustomization.yaml](../../k8s/kustomization.yaml) to the matching HTTPS
origin. An empty origin disables webhook registration and delivery.

Register the callback using the exact URL
`$TRELLO_CALLBACK_ORIGIN/trello/webhook/<URL-encoded-token>`. The token
comes from `integrations-runtime`. The receiver checks Trello's signature
against the exact callback URL and the app secret from `trello-credentials`.
Keep the token out of request logs and shared command output.

A valid registration HEAD returns HTTP 200. Accepted events land in the
`integrations:events` Redis stream. The internal `/healthz` endpoint
checks Redis and `/livez` checks the process. Restrict the public route to
the webhook path and keep the receiver's `/events` endpoint internal.
