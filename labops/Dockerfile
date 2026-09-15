FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod ./
COPY main.go main_test.go index.html ./
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /labops .

FROM scratch
COPY --from=build /labops /labops
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/labops"]
