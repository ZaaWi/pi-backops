FROM node:22-alpine AS ui
WORKDIR /src/ui
COPY labops/ui/package.json labops/ui/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY labops/ui/ .
RUN npm run build

FROM golang:1.26 AS build
WORKDIR /src/labops
COPY labops/go.mod labops/go.sum ./
COPY labops/database/backup-schema.yaml ./database/
COPY labops/*.go labops/bootstrapconfig.yaml ./
COPY k8s/labops.yaml k8s/networkpolicies.yaml k8s/signal-bot.yaml /src/k8s/
COPY k8s/platform-rbac/labops-observability.yaml /src/k8s/platform-rbac/
COPY --from=ui /src/ui/dist ./ui/dist
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /labops .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata restic rclone postgresql-client sqlite tar zstd \
 && pg_dumpall --version && sqlite3 --version && restic version && rclone version
COPY --from=build /labops /labops
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/labops"]
