FROM --platform=$BUILDPLATFORM node:22-alpine AS ui
WORKDIR /src/ui
COPY labops/ui/package.json labops/ui/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY labops/ui/ .
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src/labops
COPY labops/go.mod labops/go.sum ./
COPY labops/internal/ ./internal/
COPY labops/cmd/ ./cmd/
COPY labops/*.go labops/bootstrapconfig.yaml ./
COPY k8s/labops.yaml k8s/networkpolicies.yaml k8s/signal-bot.yaml /src/k8s/
COPY k8s/platform-rbac/labops-observability.yaml /src/k8s/platform-rbac/
COPY --from=ui /src/ui/dist ./ui/dist
# Share the native test layer across targets and cross-compile the static binary.
RUN CGO_ENABLED=0 go test -count=1 ./...
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /labops ./cmd/labops

FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata restic rclone postgresql-client sqlite tar zstd \
 && pg_dumpall --version && sqlite3 --version && restic version && rclone version
COPY --from=build /labops /labops
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/labops"]
