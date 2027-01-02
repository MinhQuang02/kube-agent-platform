# Image registry and tag used by docker-* and deploy targets.
REGISTRY ?= ghcr.io/minhquang02
TAG ?= dev
CONTROLLER_IMG ?= $(REGISTRY)/kap-controller:$(TAG)
SERVER_IMG ?= $(REGISTRY)/kap-server:$(TAG)
INIT_IMG ?= $(REGISTRY)/kap-init:$(TAG)
SIDECAR_IMG ?= $(REGISTRY)/kap-sidecar:$(TAG)
NODE_AGENT_IMG ?= $(REGISTRY)/kap-node-agent:$(TAG)
CONSOLE_IMG ?= $(REGISTRY)/kap-console:$(TAG)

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
HELM_VERSION ?= v4.3.3
CRDIFY_VERSION ?= v0.6.0

LOCALBIN ?= $(shell pwd)/bin
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
PROMETHEUS_IMG ?= prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT ?= $(LOCALBIN)/golangci-lint
KUSTOMIZE ?= $(LOCALBIN)/kustomize
KIND ?= $(LOCALBIN)/kind
HELM ?= $(LOCALBIN)/helm
CRDIFY ?= $(LOCALBIN)/crdify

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
# Only the kap.dev API defines custom resources; the records.kap.dev types are
# served by kap-server and need no generated code.
generate: controller-gen ## Generate DeepCopy implementations.
	$(CONTROLLER_GEN) object paths="./api/v1beta1/..."

.PHONY: manifests
manifests: controller-gen ## Generate CRD and RBAC manifests.
	$(CONTROLLER_GEN) crd paths="./api/v1beta1/..." output:crd:artifacts:config=config/crd/bases
	go run ./hack/crdversions config/crd/bases
	$(CONTROLLER_GEN) rbac:roleName=kap-controller paths="./internal/controller/..." output:rbac:artifacts:config=config/rbac
	$(CONTROLLER_GEN) rbac:roleName=kap-server paths="./internal/server/..." output:rbac:artifacts:config=config/server
	$(MAKE) --no-print-directory chart-files

# The Helm chart renders the generated CRDs and roles, the alerting rules, the
# TracingPolicy and the dashboards from copies in charts/kap/files.
.PHONY: chart-files
chart-files: ## Copy the manifests that the Helm chart renders into charts/kap/files.
	rm -f charts/kap/files/crds/*.yaml charts/kap/files/dashboards/*.json
	cp config/crd/bases/*.yaml charts/kap/files/crds/
	cp config/rbac/role.yaml charts/kap/files/rbac/controller-role.yaml
	cp config/server/role.yaml charts/kap/files/rbac/server-role.yaml
	cp config/rbac/aggregate_roles.yaml charts/kap/files/rbac/aggregate-roles.yaml
	cp config/prometheus/rules.yaml charts/kap/files/prometheus/rules.yaml
	cp config/tetragon/tracing_policy.yaml charts/kap/files/tetragon/tracing-policy.yaml
	cp config/grafana/dashboards/*.json charts/kap/files/dashboards/

.PHONY: verify-generated
verify-generated: generate manifests ## Fail if generated files are out of date.
	@test -z "$$(git status --porcelain -- api config charts)" || \
		(git status --porcelain -- api config charts; git diff -- api config charts; \
		echo "Generated files are out of date: run 'make generate manifests'"; exit 1)

# The last release that the working tree is based on.
CRDS_BASE ?= $(shell git describe --tags --abbrev=0 --match 'v*')

.PHONY: verify-crds
verify-crds: crdify ## Fail if the CRDs are not compatible with those of the last release.
	@test -n "$(CRDS_BASE)" || (echo "no release found: fetch the tags, or set CRDS_BASE"; exit 1)
	@mkdir -p $(LOCALBIN)/crds-base
	@for f in config/crd/bases/*.yaml; do \
		base="$(LOCALBIN)/crds-base/$$(basename "$$f")"; \
		git show "$(CRDS_BASE):$$f" > "$$base" 2>/dev/null || continue; \
		echo "==> $$f"; \
		$(CRDIFY) "file://$$base" "file://$$f" || exit 1; \
	done

.PHONY: fmt
fmt: golangci-lint ## Format code.
	$(GOLANGCI_LINT) fmt ./...

.PHONY: vet
vet: ## Run go vet.
	go vet ./...

.PHONY: lint
lint: golangci-lint ## Run golangci-lint.
	$(GOLANGCI_LINT) run ./...

.PHONY: chart-lint
chart-lint: helm ## Lint the Helm chart and render it with each values file of charts/kap/ci.
	$(HELM) lint --strict charts/kap
	$(HELM) template kap charts/kap --namespace kap-system > /dev/null
	@for f in charts/kap/ci/*-values.yaml; do \
		echo "==> $$f"; \
		$(HELM) lint --strict charts/kap --values "$$f" && \
		$(HELM) template kap charts/kap --namespace kap-system --values "$$f" > /dev/null || exit 1; \
	done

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

.PHONY: test-rules
test-rules: ## Unit test the platform's alerts and the rules generated for SLOs with promtool (requires Docker).
	docker run --rm -v "$(CURDIR)/internal/controller/testdata:/rules:ro" -w /rules \
		--entrypoint promtool $(PROMETHEUS_IMG) test rules slo-rules.test.yaml
	mkdir -p $(LOCALBIN)/rules
	sed '1,/^spec:/d; s/^  //' config/prometheus/rules.yaml > $(LOCALBIN)/rules/rules.yaml
	cp test/prometheus/rules.test.yaml $(LOCALBIN)/rules/
	docker run --rm -v "$(LOCALBIN)/rules:/rules:ro" -w /rules \
		--entrypoint promtool $(PROMETHEUS_IMG) test rules rules.test.yaml

.PHONY: test-dashboards
test-dashboards: ## Check the queries of the Grafana dashboards with promtool (requires Docker and jq).
	mkdir -p $(LOCALBIN)/dashboards
	jq -s "$$DASHBOARD_QUERIES" config/grafana/dashboards/*.json > $(LOCALBIN)/dashboards/queries.yaml
	docker run --rm -v "$(LOCALBIN)/dashboards:/rules:ro" -w /rules \
		--entrypoint promtool $(PROMETHEUS_IMG) check rules queries.yaml

# DASHBOARD_QUERIES turns the queries of the dashboards into recording rules,
# with the dashboard variables replaced by sample values.
define DASHBOARD_QUERIES
{groups: [{name: "dashboards", rules: ([.[] | .. | objects | select(has("expr")) | .expr
  | gsub("\\$$__rate_interval"; "5m") | gsub("\\$$__range"; "1d") | gsub("\\$$(namespace|agent)"; "x")]
  | to_entries | map({record: "dashboard:query_\(.key)", expr: .value}))}]}
endef
export DASHBOARD_QUERIES

.PHONY: test-e2e
test-e2e: ## Run end-to-end tests against the current kubectl context.
	go test ./test/e2e/... -tags e2e -v -count=1 -timeout 20m

.PHONY: test-upgrade
test-upgrade: ## Upgrade the Helm release in the current cluster to this chart with the images of TAG, roll it back and upgrade it again.
	KAP_E2E_UPGRADE_TO="$(CURDIR)/charts/kap --set image.registry=$(REGISTRY) --set image.tag=$(TAG)" \
		go test ./test/e2e -tags e2e -v -count=1 -timeout 40m -run '^TestUpgrade$$'

.PHONY: test-perf
test-perf: ## Measure the sidecar's overhead against the current kubectl context.
	KAP_E2E_PERF=1 go test ./test/e2e/... -tags e2e -v -count=1 -timeout 30m -run TestSidecarOverhead

.PHONY: test-load
test-load: setup-envtest ## Measure the control plane with a large fleet, and interrupt its parts (requires KAP_TEST_DATABASE_URL).
	KUBEBUILDER_ASSETS="$$($(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" \
		go test ./test/load -tags load -v -count=1 -timeout 60m

##@ Build

.PHONY: web
web: ## Build the web console into web/dist, where the console binary embeds it.
	cd web && npm ci --no-audit --no-fund && npm run build

.PHONY: web-test
web-test: ## Lint, type-check and test the web console.
	cd web && npm ci --no-audit --no-fund && npm run lint && npm run typecheck && npm test

.PHONY: build
build: ## Build binaries into bin/; the console embeds web/dist as last built by make web.
	for c in controller server sidecar init console; do \
		CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(LOCALBIN)/kap-$$c ./cmd/$$c || exit 1; \
	done
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(LOCALBIN)/kubectl-kap ./cmd/kubectl-kap

PLUGIN_PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

.PHONY: plugin-dist
plugin-dist: ## Build the kubectl plugin archives for all platforms into dist/.
	mkdir -p dist
	for p in $(PLUGIN_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=""; [ "$$os" = windows ] && ext=.exe; \
		dir=$$(mktemp -d); \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o $$dir/kubectl-kap$$ext ./cmd/kubectl-kap || exit 1; \
		cp LICENSE $$dir/; \
		tar -C $$dir -czf dist/kubectl-kap_$${os}_$${arch}.tar.gz kubectl-kap$$ext LICENSE || exit 1; \
		rm -rf $$dir; \
	done

.PHONY: run
run: manifests ## Run the controller against the current kubectl context.
	go run ./cmd/controller --metrics-secure=false --metrics-bind-address=:8080 --enable-webhooks=false

.PHONY: docker-build
docker-build: ## Build the controller, server, sidecar, init, node agent and console images.
	$(call build-image,controller,$(CONTROLLER_IMG))
	$(call build-image,server,$(SERVER_IMG))
	$(call build-image,sidecar,$(SIDECAR_IMG))
	$(call build-image,init,$(INIT_IMG),--target init)
	$(call build-image,node-agent,$(NODE_AGENT_IMG))
	$(call build-image,console,$(CONSOLE_IMG),--target console)

# build-image builds the binary $(1) into the image $(2); $(3) holds extra flags.
define build-image
	$(CONTAINER_TOOL) build --build-arg BINARY=$(1) $(3) \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
		-t $(2) .
endef

.PHONY: docker-push
docker-push: ## Push the controller, server, sidecar, init, node agent and console images.
	$(CONTAINER_TOOL) push $(CONTROLLER_IMG)
	$(CONTAINER_TOOL) push $(SERVER_IMG)
	$(CONTAINER_TOOL) push $(SIDECAR_IMG)
	$(CONTAINER_TOOL) push $(INIT_IMG)
	$(CONTAINER_TOOL) push $(NODE_AGENT_IMG)
	$(CONTAINER_TOOL) push $(CONSOLE_IMG)

# set-images points the kustomizations at the configured images; restore-images
# reverts the change.
define set-images
	cd config/manager && $(KUSTOMIZE) edit set image controller=$(CONTROLLER_IMG) sidecar=$(SIDECAR_IMG) init=$(INIT_IMG)
	cd config/server && $(KUSTOMIZE) edit set image server=$(SERVER_IMG)
	cd config/console && $(KUSTOMIZE) edit set image console=$(CONSOLE_IMG)
	cd config/tetragon && $(KUSTOMIZE) edit set image node-agent=$(NODE_AGENT_IMG)
endef
define restore-images
	git checkout -- config/manager/kustomization.yaml config/server/kustomization.yaml config/console/kustomization.yaml config/tetragon/kustomization.yaml
endef

.PHONY: build-installer
build-installer: manifests kustomize ## Render the install manifests into dist/: install.yaml, crds.yaml and the optional tetragon.yaml and dashboards.yaml.
	mkdir -p dist
	$(set-images)
	$(KUSTOMIZE) build config/default > dist/install.yaml
	$(KUSTOMIZE) build config/crd > dist/crds.yaml
	$(KUSTOMIZE) build config/tetragon > dist/tetragon.yaml
	$(KUSTOMIZE) build config/grafana > dist/dashboards.yaml
	$(restore-images)

##@ Deployment

.PHONY: install
install: manifests kustomize ## Install CRDs into the current cluster.
	$(KUSTOMIZE) build config/crd | kubectl apply --server-side -f -

.PHONY: uninstall
uninstall: kustomize ## Uninstall CRDs from the current cluster.
	$(KUSTOMIZE) build config/crd | kubectl delete --ignore-not-found -f -

.PHONY: deploy
deploy: manifests kustomize ## Deploy the platform to the current cluster.
	$(set-images)
	$(KUSTOMIZE) build config/default | kubectl apply --server-side -f -
	$(restore-images)

HELM_RELEASE ?= kap
HELM_NAMESPACE ?= kap-system
HELM_ARGS ?=

.PHONY: helm-deploy
helm-deploy: helm ## Install or upgrade the Helm chart with the images of REGISTRY and TAG.
	$(HELM) upgrade --install $(HELM_RELEASE) charts/kap --namespace $(HELM_NAMESPACE) --create-namespace \
		--set image.registry=$(REGISTRY) --set image.tag=$(TAG) --wait --timeout 5m $(HELM_ARGS)

.PHONY: helm-undeploy
helm-undeploy: helm ## Uninstall the Helm release; the CRDs are kept.
	$(HELM) uninstall $(HELM_RELEASE) --namespace $(HELM_NAMESPACE)

.PHONY: deploy-tetragon
deploy-tetragon: kustomize ## Deploy the node agent and its TracingPolicy to a cluster that runs Tetragon.
	$(set-images)
	$(KUSTOMIZE) build config/tetragon | kubectl apply --server-side -f -
	$(restore-images)

.PHONY: undeploy
undeploy: kustomize ## Remove the platform from the current cluster.
	$(KUSTOMIZE) build config/default | kubectl delete --ignore-not-found -f -

.PHONY: kind-create
kind-create: kind ## Create a local kind cluster.
	$(KIND) get clusters | grep -qx $(KIND_CLUSTER) || $(KIND) create cluster --name $(KIND_CLUSTER)

.PHONY: kind-load
kind-load: kind docker-build ## Build the images and load them into the kind cluster.
	$(KIND) load docker-image $(CONTROLLER_IMG) $(SERVER_IMG) $(SIDECAR_IMG) $(INIT_IMG) $(NODE_AGENT_IMG) $(CONSOLE_IMG) --name $(KIND_CLUSTER)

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

.PHONY: helm
helm: $(LOCALBIN) ## Install helm.
	@test -x $(HELM) && $(HELM) version --short | grep -q $(HELM_VERSION) || \
		GOBIN=$(LOCALBIN) go install helm.sh/helm/v4/cmd/helm@$(HELM_VERSION)

.PHONY: crdify
crdify: $(LOCALBIN) ## Install crdify.
	@test -x $(CRDIFY) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/crdify@$(CRDIFY_VERSION)

.PHONY: kind
kind: $(LOCALBIN) ## Install kind.
	@test -x $(KIND) || GOBIN=$(LOCALBIN) go install sigs.k8s.io/kind@$(KIND_VERSION)
