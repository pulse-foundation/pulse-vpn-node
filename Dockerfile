FROM metacubex/mihomo:v1.19.34@sha256:4c2495d705f152897a58eac410350f243835fd01ce2fe44949a571faa824d532 AS core
FROM golang:1.27-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS check
WORKDIR /src
ENV GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN test "$(go env GOVERSION)" = "go$(sed -n 's/^go //p' go.mod)"
RUN go mod download
ENV GOPROXY=off
COPY cmd ./cmd
COPY internal ./internal
COPY tests ./tests
RUN test -z "$(gofmt -l cmd internal tests)" && go vet ./... && go test ./... && go test -race ./...
RUN go vet -tags=integration ./tests/integration && go test -tags=integration -run '^$' ./tests/integration
ARG NODE_VERSION=dev
ARG NODE_COMMIT=unknown
RUN CGO_ENABLED=0 go build -ldflags="-X github.com/pulse-foundation/pulse-vpn-node/internal/buildinfo.version=${NODE_VERSION} -X github.com/pulse-foundation/pulse-vpn-node/internal/buildinfo.commit=${NODE_COMMIT}" -trimpath -o /out/pulse-vpn-node ./cmd/pulse-vpn-node

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS runtime
RUN apk add --no-cache \
    busybox=1.37.0-r32 busybox-binsh=1.37.0-r32 ssl_client=1.37.0-r32 \
    libcrypto3=3.5.10-r0 libssl3=3.5.10-r0
COPY --from=check /out/pulse-vpn-node /usr/local/bin/pulse-vpn-node
COPY --from=core /mihomo /usr/local/bin/mihomo
COPY --from=check /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY LICENSE docs/dependencies.md /usr/share/doc/pulse-vpn-node/
RUN mkdir -p /run/pulse-node && chown 10001:10001 /run/pulse-node && chmod 700 /run/pulse-node
USER 10001:10001
ENV PULSE_NODE_LISTEN=0.0.0.0:8080
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/pulse-vpn-node"]
