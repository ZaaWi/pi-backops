# pi-backops

Backops runs four workloads in the Kubernetes namespace `backops`.

| Workload | Purpose |
| --- | --- |
| `labops` | Authenticated operations console, backup scheduler and workers, cluster inventory, and Watchdog alarms |
| `signal-bot` | Signal commands, chat, and Watchdog notifications |
| `signal-api` | Internal Signal REST API and persistent account state |
| `integrations-receiver` | Trello webhook verification and Redis event ingestion |

[Deployment and secret contracts](k8s/README.md) · [LabOps](labops/README.md) ·
[Cloud backup and recovery](docs/BACKUP.md) · [HTTPS access](docs/LABOPS-HTTPS.md) · [Signal and Trello operations](deploy/integrations/USAGE.md)

## Local verification

With Node.js 22, Go 1.26 or later, Python, pytest, and kubectl installed, run
these commands from the repository root.

```sh
(cd labops/ui && npm ci && npm run build)
(cd labops && go vet ./... && go test -count=1 ./...)
python3 -m pytest deploy/integrations/tests scripts
kubectl kustomize k8s
kubectl kustomize k8s/platform-rbac
```

The backup integration test uses an isolated schema when `BACKUP_TEST_DSN`
points to a disposable PostgreSQL database. Install Restic, rclone and SQLite
to exercise the local repository and WAL tests.

The UI build includes TypeScript checking. Build the LabOps container with
`docker build -f labops/Dockerfile -t labops:local .`.
