# syntax=docker/dockerfile:1
# The mock model server and the load generator of the end-to-end tests.
# Built from the repository root: docker build -f test/e2e/mockllm/Dockerfile .
FROM golang:1.27@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY test/e2e/mockllm/ test/e2e/mockllm/
COPY test/e2e/loadgen/ test/e2e/loadgen/
COPY internal/oidc/oidctest/ internal/oidc/oidctest/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /mockllm ./test/e2e/mockllm && \
    CGO_ENABLED=0 go build -trimpath -o /loadgen ./test/e2e/loadgen

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=builder /mockllm /mockllm
COPY --from=builder /loadgen /loadgen
USER 65532:65532
ENTRYPOINT ["/mockllm"]
