# Backops deployment

Argo CD renders this directory for the `backops` application. The platform
provisions the namespace, Pod Security labels, quota, limits, and default-deny
network policy. The Backops application includes `platform-rbac/` for inventory, named runtime resources, CronJob control and TokenReview. Sync the dedicated Backops Argo CD project first. The application also renders retained PVs
and a key reader Role and binding in `kube-system`. Verify project scope before
sync. LabOps runs in operator mode.

Use [Connect Cloud Storage](../docs/BACKUP.md) to provision the runtime
[backup credentials](backup-credentials.example.yaml). Provision the six
Secrets below through the vault in namespace `backops`.

| Secret | Consumer |
| --- | --- |
| [`labops-auth-secret`](labops-auth-secret.example.yaml) | Traefik BasicAuth |
| [`labops-tls`](labops-tls.example.yaml) | LabOps HTTPS Ingress |
| [`labops-db-credentials`](labops-db-credentials.example.yaml) | LabOps PostgreSQL and Redis client |
| [`integrations-runtime`](integrations-runtime.example.yaml) | Signal bot and Trello receiver |
| [`signal-bot-runtime`](signal-bot-runtime.example.yaml) | Signal account, senders, and inference credentials |
| [`trello-credentials`](trello-credentials.example.yaml) | Trello receiver and callback registration |

Confirm the Redis ACL, PostgreSQL schema, and upstream API access before
synchronizing workloads. Preserve the existing Signal volume binding.
See the [HTTPS guide](../docs/LABOPS-HTTPS.md) and
[Signal and Trello guide](../deploy/integrations/USAGE.md) for setup and checks.

Render both Kustomizations from the repository root. Client-side apply
validation additionally needs discovery and schemas for the Kubernetes and
Traefik resource types.

```sh
kubectl kustomize k8s
kubectl kustomize k8s/platform-rbac
```
