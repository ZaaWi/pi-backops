# LabOps Control Plane

LabOps is the operational control plane for the homelab. It combines health
and inventory views with a deliberately narrow catalog of validated, audited
runtime changes. It does not expose a generic Kubernetes proxy or raw Secret
editor.

The first-class **Signal Bot** section manages assistant behavior, routing,
privacy, and its masked phone allowlist. Normal settings are written to the
live `integrations/signal-bot-config` ConfigMap and observed by the bot within
about 10 seconds, without a YAML edit, redeploy, or restart. The allowlist is
stored write-only in `signal-bot-runtime` and is hot-refreshed by the bot.

Gateway provider keys are still injected into LiteLLM as environment
variables. LabOps therefore owns their temporary rolling-activation workflow:
write and verify the Secret, roll the gateway, wait for the new Deployment
generation to become ready, and restore the previous value if activation
fails. The UI does not claim that a Secret-only write is applied.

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
docker build --platform linux/arm64 -t docker.io/mhmdzawi/labops:20260916-ui2 .
docker save docker.io/mhmdzawi/labops:20260916-ui2 \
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
