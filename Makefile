# Image registry and tag used by docker-* and deploy targets.
REGISTRY ?= ghcr.io/minhquang02
TAG ?= dev
CONTROLLER_IMG ?= $(REGISTRY)/kap-controller:$(TAG)
SIDECAR_IMG ?= $(REGISTRY)/kap-sidecar:$(TAG)

# Build metadata injected into binaries.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
VERSION_PKG := github.com/MinhQuang02/kube-agent-platform/internal/version
LDFLAGS := -s -w -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).Date=$(DATE)

# Tool versions.
CONTROLLER_TOOLS_VERSION ?= v0.23.0
ENVTEST_VERSION ?= release-0.25
ENVTEST_K8S_VERSION ?= 1.37.0
GOLANGCI_LINT_VERSION ?= v2.16.0
KUSTOMIZE_VERSION ?= v5.8.3
KIND_VERSION ?= v0.33.0

LOCALBIN ?= $(shell pwd)/bin
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT ?= $(LOCALBIN)/golangci-lint
KUSTOMIZE ?= $(LOCALBIN)/kustomize
KIND ?= $(LOCALBIN)/kind

KIND_CLUSTER ?= kap-dev
CONTAINER_TOOL ?= docker

SHELL := /usr/bin/env bash -o pipefail
.SHELLFLAGS := -ec

.DEFAULT_GOAL := help

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: generate
generate: controller-gen ## Generate DeepCopy implementations.
	$(CONTROLLER_GEN) object paths="./api/..."

.PHONY: manifests
manifests: controller-gen ## Generate CRD and RBAC manifests.
	$(CONTROLLER_GEN) crd paths="./api/..." output:crd:artifacts:config=config/crd/bases
	$(CONTROLLER_GEN) rbac:roleName=kap-controller paths="./internal/controller/..." output:rbac:artifacts:config=config/rbac

.PHONY: verify-generated
verify-generated: generate manifests ## Fail if generated files are out of date.
	@git diff --exit-code -- api config || (echo "Generated files are out of date: run 'make generate manifests'" && exit 1)

.PHONY: fmt
fmt: golangci-lint ## Format code.
	$(GOLANGCI_LINT) fmt ./...

.PHONY: vet
vet: ## Run go vet.
	go vet ./...

.PHONY: lint
lint: golangci-lint ## Run golangci-lint.
	$(GOLANGCI_LINT) run ./...

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint and apply fixes.
	$(GOLANGCI_LINT) run --fix ./...

.PHONY: tidy
tidy: ## Tidy go.mod and fail if it changes.
	go mod tidy
	@git diff --exit-code -- go.mod go.sum || (echo "go.mod/go.sum are not tidy: run 'go mod tidy'" && exit 1)

.PHONY: test
test: setup-envtest ## Run unit and integration tests.
	KUBEBUILDER_ASSETS="$$($(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" \
		go test ./... -race -coverprofile cover.out -covermode atomic

.PHONY: test-e2e
test-e2e: ## Run end-to-end tests against the current kubectl context.
	go test ./test/e2e/... -tags e2e -v -count=1 -timeout 20m

##@ Build

.PHONY: build
build: ## Build binaries into bin/.
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(LOCALBIN)/kap-controller ./cmd/controller
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(LOCALBIN)/kap-sidecar ./cmd/sidecar

.PHONY: run
run: manifests ## Run the controller against the current kubectl context.
	go run ./cmd/controller --metrics-secure=false --metrics-bind-address=:8080

.PHONY: docker-build
docker-build: ## Build the controller and sidecar images.
	$(CONTAINER_TOOL) build --build-arg BINARY=controller \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
		-t $(CONTROLLER_IMG) .
	$(CONTAINER_TOOL) build --build-arg BINARY=sidecar \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
		-t $(SIDECAR_IMG) .

.PHONY: docker-push
docker-push: ## Push the controller and sidecar images.
	$(CONTAINER_TOOL) push $(CONTROLLER_IMG)
	$(CONTAINER_TOOL) push $(SIDECAR_IMG)

.PHONY: build-installer
build-installer: manifests kustomize ## Render a single install manifest into dist/install.yaml.
	mkdir -p dist
	cd config/manager && $(KUSTOMIZE) edit set image controller=$(CONTROLLER_IMG)
	$(KUSTOMIZE) build config/default > dist/install.yaml
	git checkout -- config/manager/kustomization.yaml

##@ Deployment

.PHONY: install
install: manifests kustomize ## Install CRDs into the current cluster.
	$(KUSTOMIZE) build config/crd | kubectl apply --server-side -f -

.PHONY: uninstall
uninstall: kustomize ## Uninstall CRDs from the current cluster.
	$(KUSTOMIZE) build config/crd | kubectl delete --ignore-not-found -f -

.PHONY: deploy
deploy: manifests kustomize ## Deploy the platform to the current cluster.
	cd config/manager && $(KUSTOMIZE) edit set image controller=$(CONTROLLER_IMG)
	$(KUSTOMIZE) build config/default | kubectl apply --server-side -f -
	git checkout -- config/manager/kustomization.yaml

.PHONY: undeploy
undeploy: kustomize ## Remove the platform from the current cluster.
	$(KUSTOMIZE) build config/default | kubectl delete --ignore-not-found -f -

.PHONY: kind-create
kind-create: kind ## Create a local kind cluster.
	$(KIND) get clusters | grep -qx $(KIND_CLUSTER) || $(KIND) create cluster --name $(KIND_CLUSTER)

.PHONY: kind-load
kind-load: kind docker-build ## Build the controller image and load it into the kind cluster.
	$(KIND) load docker-image $(CONTROLLER_IMG) --name $(KIND_CLUSTER)

.PHONY: kind-delete
kind-delete: kind ## Delete the local kind cluster.
	$(KIND) delete cluster --name $(KIND_CLUSTER)

##@ Tools

$(LOCALBIN):
	mkdir -p $(LOCALBIN)

.PHONY: controller-gen
controller-gen: $(LOCALBIN) ## Install controller-gen.
	@test -x $(CONTROLLER_GEN) && $(CONTROLLER_GEN) --version | grep -q $(CONTROLLER_TOOLS_VERSION) || \
		GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

.PHONY: setup-envtest
setup-envtest: $(LOCALBIN) ## Install setup-envtest.
	@test -x $(ENVTEST) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)

.PHONY: golangci-lint
golangci-lint: $(LOCALBIN) ## Install golangci-lint.
	@test -x $(GOLANGCI_LINT) && $(GOLANGCI_LINT) version | grep -q $(GOLANGCI_LINT_VERSION:v%=%) || \
		GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: kustomize
kustomize: $(LOCALBIN) ## Install kustomize.
	@test -x $(KUSTOMIZE) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/kustomize/kustomize/v5@$(KUSTOMIZE_VERSION)

.PHONY: kind
kind: $(LOCALBIN) ## Install kind.
	@test -x $(KIND) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/kind@$(KIND_VERSION)
