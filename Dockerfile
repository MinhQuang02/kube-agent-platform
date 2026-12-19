# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS builder
ARG TARGETOS
ARG TARGETARCH
ARG BINARY=controller
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown

WORKDIR /workspace
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags "-s -w \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Version=${VERSION} \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Commit=${COMMIT} \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Date=${DATE}" \
      -o /out/app ./cmd/${BINARY}

# The traffic redirection init container needs the iptables binaries.
FROM registry.k8s.io/build-image/distroless-iptables:v0.11.3@sha256:59e36fe0907c035386bde9c9030ba5eeacb3c3eb7c1a8aade9ccaa9e3856b146 AS init
COPY --from=builder /out/app /kap-init
ENTRYPOINT ["/kap-init"]

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=builder /out/app /app
USER 65532:65532
ENTRYPOINT ["/app"]
