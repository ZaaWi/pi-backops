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
docker build --platform linux/arm64 -t docker.io/mhmdzawi/labops:20260921-direct1 .
docker save docker.io/mhmdzawi/labops:20260921-direct1 \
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
