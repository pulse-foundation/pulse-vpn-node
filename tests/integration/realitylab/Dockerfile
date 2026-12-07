FROM golang:1.27-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
WORKDIR /src
ENV GOTOOLCHAIN=local GOPROXY=off
COPY go.mod go.sum ./
RUN test "$(go env GOVERSION)" = "go$(sed -n 's/^go //p' go.mod)"
COPY internal/node ./internal/node
COPY tests/integration/realitylab ./tests/integration/realitylab
RUN CGO_ENABLED=0 go build -trimpath -o /out/reality-lab ./tests/integration/realitylab
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
COPY --from=build /out/reality-lab /usr/local/bin/reality-lab
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/reality-lab"]
