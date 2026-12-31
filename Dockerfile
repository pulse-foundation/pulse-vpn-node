FROM scratch AS hysteria-amd64
ADD --chmod=0555 --checksum=sha256:365d2ad2c8c3c5318930ed85f9ed2c204154af4159da327d44253f66fc200115 https://github.com/HyNetworks/hysteria/releases/download/app/v2.14.1/hysteria-linux-amd64 /hysteria
FROM scratch AS hysteria-arm64
ADD --chmod=0555 --checksum=sha256:01dc94b66fbe0b59e8ccfcc9884bf86436f705aa85d5ad91b41e4392edc2ac18 https://github.com/HyNetworks/hysteria/releases/download/app/v2.14.1/hysteria-linux-arm64 /hysteria
FROM hysteria-${TARGETARCH} AS hysteria

FROM metacubex/mihomo:v1.19.36@sha256:56cc59a16cd78486be9d02b48a3d43ce2581c49e3392f16022ce8b79a6599cfd AS core
FROM golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS check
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

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS runtime
RUN apk add --no-cache \
    busybox=1.38.0-r13 busybox-binsh=1.38.0-r13 ssl_client=1.38.0-r13 \
    libcrypto3=3.5.10-r0 libssl3=3.5.10-r0
COPY --from=check /out/pulse-vpn-node /usr/local/bin/pulse-vpn-node
COPY --from=hysteria /hysteria /usr/local/bin/hysteria
COPY --from=core /mihomo /usr/local/bin/mihomo
COPY --from=check /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ADD --checksum=sha256:b279cfdac4db4b077f0660b5d8156d50a8bc7bd410036dc356499af43c4e84f5 --chmod=0444 https://raw.githubusercontent.com/apernet/hysteria/9e099131c474a699d2c310bab676d0d717c497f0/LICENSE.md /usr/share/doc/pulse-vpn-node/hysteria-LICENSE.md
COPY LICENSE docs/dependencies.md /usr/share/doc/pulse-vpn-node/
RUN mkdir -p /run/pulse-node && chown 10001:10001 /run/pulse-node && chmod 700 /run/pulse-node
USER 10001:10001
ENV PULSE_NODE_LISTEN=0.0.0.0:8080
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/pulse-vpn-node"]
