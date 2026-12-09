# Backops

Backops owns the LabOps operations portal, Watchdog, Trello receiver and
Signal integration. Argo CD runs LabOps in `labops` and the integrations in
`integrations`. The operator Roles for `gateway` and `opencode` live with
their workloads in `llm-router`.

## Development

Build the web assets with `bun install --frozen-lockfile` and `bun run build`
in `labops/ui`. Then run `go vet ./...` and `go test -count=1 ./...` in
`labops`. Build the container from the repository root with
`docker build -f labops/Dockerfile .`.

## Runtime and GitOps

- Pi-mix owns Cudy cycles and usage. Backops reads the HTTP API at
  `http://api-server.iot.svc.cluster.local:8080`, including
  `/api/cudy/cycles`, `/api/cudy/usage`, `/api/cudy/events`, and
  `/api/internal/rollup-health`. Manage billing cycles in the pi-mix dashboard.
- The LabOps cache and Watchdog keys live under `backops:*`. Runtime config
  and audits remain in `appdb`. The existing SQL contract is in
  [labops/database/gateway-config-schema.yaml](labops/database/gateway-config-schema.yaml).
- Argo CD generates the integrations code ConfigMaps from
  `deploy/integrations/kustomization.yaml`. The Trello receiver and Signal bot
  use the static integrations Redis ACL supplied by the private
  `homelab-secrets` repository.
- The workload manifests reference existing Secret names. The
  `*.example.yaml` files document required keys and stay outside the rendered
  manifests.
