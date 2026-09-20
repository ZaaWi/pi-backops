FROM node:22-alpine AS ui
WORKDIR /src/ui
COPY ui/package.json ./
RUN npm install --no-audit --no-fund
COPY ui/ .
RUN npm run build

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY *.go bootstrapconfig.yaml ./
COPY --from=ui /src/ui/dist ./ui/dist
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /labops .

FROM scratch
COPY --from=build /labops /labops
# HTTPS provider validation needs the system trust store. A scratch image has
# none, so copy the build stage's CA bundle without adding a shell or package
# manager to the runtime image.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/labops"]
