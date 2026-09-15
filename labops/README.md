# LabOps Control Plane — read-only MVP

This is the first replacement for the legacy Agent UI. It is deliberately
read-only: the HTTP server exposes no mutating endpoint, the ServiceAccount has
no Secret permission, and the Service is ClusterIP-only. The dashboard is
organized as an operations overview: health summary, searchable inventories,
explicit warning states, and responsive tables for smaller screens.

## Local test

```bash
cd labops
GOCACHE=/tmp/labops-gocache go test ./...
```

## Build for the Pi control-plane node

The current lab image is loaded directly into the-bear's K3s containerd and is
not published to a registry yet:

```bash
docker build --platform linux/arm64 -t docker.io/mhmdzawi/labops:20260916-ui1 .
docker save docker.io/mhmdzawi/labops:20260916-ui1 \
  | ssh the-bear 'sudo -n k3s ctr images import -'
```

Then validate and apply the manifests from `the-bear` using the normal
server-side dry-run workflow:

```bash
kubectl apply --dry-run=server -k labops/
kubectl apply -k labops/
kubectl -n labops rollout status deployment/labops --timeout=180s
```

Access is intentionally local to the operator session:

```bash
kubectl -n labops port-forward service/labops 8080:8080
```

Open `http://127.0.0.1:8080`. There is no NodePort or Ingress yet.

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
approved non-secret ConfigMap metadata, and safe read/API warnings. It does not
show Secret values, expose an arbitrary Kubernetes API proxy, edit YAML, or
perform restart/scale/delete actions. Those require a later authenticated
milestone with explicit audit and confirmation.
