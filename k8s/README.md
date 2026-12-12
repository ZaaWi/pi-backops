# Backops deployment

Argo CD renders this directory for the `backops` application. The platform
provisions the namespace, Pod Security labels, quota, limits, and default-deny
network policy. A platform administrator manages the cluster-wide and
cross-namespace read permissions from `platform-rbac/` as a separate
Kustomization. LabOps runs with mutations disabled in the application profile.

Provision these seven Secrets through the vault in namespace `backops`. The
linked files document the key contracts and are outside both Kustomizations.

| Secret | Consumer |
| --- | --- |
| [`backup-credentials`](backup-credentials.example.yaml) | [Backup workers](../docs/BACKUP.md) |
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
