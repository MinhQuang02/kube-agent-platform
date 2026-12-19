# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS source
WORKDIR /workspace
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/

FROM source AS builder
ARG TARGETOS
ARG TARGETARCH
ARG BINARY=controller
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags "-s -w \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Version=${VERSION} \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Commit=${COMMIT} \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Date=${DATE}" \
      -o /out/app ./cmd/${BINARY}

# The web console's single-page application, embedded into the console binary.
FROM --platform=$BUILDPLATFORM node:25-alpine@sha256:bdf2cca6fe3dabd014ea60163eca3f0f7015fbd5c7ee1b0e9ccb4ced6eb02ef4 AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM source AS console-builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
COPY web/web.go web/
COPY --from=web /web/dist/ web/dist/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags "-s -w \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Version=${VERSION} \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Commit=${COMMIT} \
        -X github.com/MinhQuang02/kube-agent-platform/internal/version.Date=${DATE}" \
      -o /out/app ./cmd/console

# The traffic redirection init container needs the iptables binaries.
FROM registry.k8s.io/build-image/distroless-iptables:v0.11.3@sha256:59e36fe0907c035386bde9c9030ba5eeacb3c3eb7c1a8aade9ccaa9e3856b146 AS init
COPY --from=builder /out/app /kap-init
ENTRYPOINT ["/kap-init"]

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS console
COPY --from=console-builder /out/app /app
USER 65532:65532
ENTRYPOINT ["/app"]

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=builder /out/app /app
USER 65532:65532
ENTRYPOINT ["/app"]
