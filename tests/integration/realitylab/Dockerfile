FROM golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
WORKDIR /src
ENV GOTOOLCHAIN=local GOPROXY=off
COPY go.mod go.sum ./
RUN test "$(go env GOVERSION)" = "go$(sed -n 's/^go //p' go.mod)"
COPY internal/node ./internal/node
COPY tests/integration/realitylab ./tests/integration/realitylab
RUN CGO_ENABLED=0 go build -trimpath -o /out/reality-lab ./tests/integration/realitylab
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk add --no-cache \
    busybox=1.38.0-r13 busybox-binsh=1.38.0-r13 ssl_client=1.38.0-r13 \
    libcrypto3=3.5.10-r0 libssl3=3.5.10-r0
COPY --from=build /out/reality-lab /usr/local/bin/reality-lab
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/reality-lab"]
