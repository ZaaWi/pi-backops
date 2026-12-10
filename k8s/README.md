# Backops cutover manifests

Use `k8s/` as the Kustomize source for the Backops Application in the approved cutover window. The namespace, Pod Security labels, quota, limits, and default-deny policy come from `pi-cluster/namespaces/backops.yaml`. The six Secrets come from the vault. A platform administrator must stage `k8s/platform-rbac/` separately because the `apps` project can sync only namespaced resources in Backops. LabOps starts with read-only access.

- Confirm the Redis ACL and the `pi-mix/api-server` endpoint before starting Backops. While inference still uses the legacy endpoints, `gateway/litellm` needs an ingress allowance for `backops` LabOps and Signal bot pods. When inference moves, update the caller URLs and confirm the `llm-router` ingress allowances.
- Coordinate the `labops.pi` route with the legacy Ingress. The Backops Ingress uses `labops-auth-secret` and `labops-tls`.
- Release and rebind the original Signal PV as described in the Pi Cluster cutover runbook before syncing the Signal deployments. The claim is prebound to that PV. Bring up `signal-api` before starting `signal-bot`.
- To enable Trello delivery, configure a trusted certificate and a public hostname on the webhook route, then set `trello-callback-origin` in `kustomization.yaml` to that HTTPS origin. Register the exact callback path `/trello/webhook/<URL-encoded token>` through the approved Trello setup. The receiver builds that URL in memory from the vault token and verifies Trello's signature with `trello-credentials/app-secret`.

Render the two sets of Kubernetes resources for client-side validation.

```sh
kubectl kustomize k8s | kubectl apply --dry-run=client --validate=strict -f -
kubectl kustomize k8s/platform-rbac | kubectl apply --dry-run=client --validate=strict -f -
```
