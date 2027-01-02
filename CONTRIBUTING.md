# Contributing to Kube Agent Platform

Thank you for your interest in contributing. This guide explains how to set up a
development environment, how the repository is organized, and how changes are
proposed and reviewed.

## Ways to contribute

- Report bugs and request features through [GitHub issues](https://github.com/MinhQuang02/kube-agent-platform/issues/new/choose).
- Improve documentation and examples.
- Fix bugs or implement features. For larger changes, open an issue first to
  discuss the design; significant architectural changes are recorded as
  [architecture decision records](docs/adr/README.md).

## Development environment

Required:

- [Go](https://go.dev/dl/) 1.27 or later
- [Docker](https://docs.docker.com/get-docker/) or another container engine
- GNU Make and a POSIX shell
- `kubectl`
- [Node.js](https://nodejs.org/) 24 or later, to work on the web console

Tools such as `controller-gen`, `setup-envtest`, `golangci-lint`, `kustomize`,
`kind` and `helm` are installed into `./bin` by the Makefile at pinned versions.

Run `make help` to list all targets. The most common ones are:

| Command | Purpose |
|---|---|
| `make generate manifests` | Regenerate DeepCopy code, CRDs and RBAC after changing API types or RBAC markers, and copy them into the Helm chart |
| `make lint` | Run `golangci-lint` |
| `make test` | Run unit tests and integration tests against a local control plane (envtest) |
| `make build` | Build binaries into `./bin` |
| `make kind-create kind-load deploy` | Run the platform in a local kind cluster with the kustomize manifests |
| `make kind-create kind-load helm-deploy` | Run the platform in a local kind cluster with the Helm chart |
| `make chart-lint` | Lint the Helm chart and render it with each values file in `charts/kap/ci` |
| `make test-e2e` | Run end-to-end tests against the current kubectl context |
| `make test-upgrade` | Upgrade an installed release to the working tree, roll it back and upgrade it again |
| `make test-perf` | Measure the sidecar's latency and memory overhead against the current kubectl context |
| `make test-load` | Measure the control plane with a large fleet and interrupt its parts, with a PostgreSQL database in `KAP_TEST_DATABASE_URL` |
| `make web-test` | Lint, type-check and unit test the web console |
| `make web` | Build the web console into `web/dist`, where the console binary embeds it |

### Web console

The console's backend serves the application from `web/dist`. During
development, run the backend against a cluster and the Vite development server,
which reloads on changes and forwards API requests to the backend:

```sh
go run ./cmd/console --kubeconfig ~/.kube/config
cd web && npm ci && npm run dev
```

Then open the URL that Vite prints. In `web/`, `npm test` runs the unit tests,
and `npm run build && npm run e2e` runs the browser tests against a mocked
backend; install their browser once with `npx playwright install chromium`.

## Repository layout

| Path | Contents |
|---|---|
| `api/v1beta1` | Go types of the custom resources |
| `cmd/` | Entry points of the binaries |
| `internal/controller` | Reconcilers of the custom resources |
| `internal/policy` | Capability and guardrail authorization engine |
| `internal/match`, `internal/money` | Pattern matching and exact cost arithmetic |
| `internal/console` | Backend of the web console: sessions and request forwarding |
| `web/` | Single-page application of the web console (React, TypeScript, Vite) |
| `config/` | Kustomize manifests: CRDs, RBAC, controller deployment and samples |
| `charts/kap` | Helm chart; `files/` holds copies of generated manifests that `make manifests` refreshes |
| `hack/crdversions` | Generator that adds the deprecated API version to the CRDs |
| `test/e2e` | End-to-end tests |
| `docs/` | User and architecture documentation |

## Making changes

1. Fork the repository and create a branch from `main`.
2. Make focused changes. Keep refactoring that is unrelated to the change out of
   the pull request.
3. Add or update tests. Bug fixes should include a test that fails without the fix.
4. If you changed API types or `+kubebuilder` markers, run `make generate manifests`
   and commit the generated files.
5. Run `make lint test` and make sure both pass.
6. Update the documentation for user-facing changes.

### Coding guidelines

- Follow standard Go style; `make fmt` formats code and organizes imports.
- Write comments that explain *why* the code does something when it is not obvious.
- Every exported identifier has a doc comment.
- Return errors with context (`fmt.Errorf("doing X: %w", err)`) instead of logging
  and continuing.
- API changes follow the [Kubernetes API conventions](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md)
  and are compatible with the last release, as [API versions](docs/reference/versions.md)
  promises. `make verify-crds` compares the CustomResourceDefinitions.

### Commit messages and pull requests

Commit messages and pull request titles follow
[Conventional Commits](https://www.conventionalcommits.org/):

```text
<type>(<optional scope>): <description>

[optional body]
```

Common types are `feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `build`, `ci`
and `chore`. Mark breaking changes with `!`, for example
`feat(api)!: rename spec.limits.maxCost`. Pull requests are squash-merged, so the
pull request title becomes the commit message on `main`.

Every pull request must pass the CI checks: lint, generated file verification,
unit and integration tests, vulnerability scanning, image build and end-to-end
tests on kind. Changes of the platform are also tested as an upgrade of the
latest release, with agents at work and a rollback.

## Releases

Releases are cut by pushing a semantic version tag (`vX.Y.Z`). The release
workflow publishes signed multi-architecture images and the signed Helm chart
to GitHub Container Registry, and creates a GitHub release with generated notes,
the `install.yaml` manifest, the chart archive and the kubectl plugin.

The workflow then verifies what it published: signatures, checksums, and an
installation of the chart on a new cluster. The `Verify release` workflow does the same
for any version when it is started by hand.
