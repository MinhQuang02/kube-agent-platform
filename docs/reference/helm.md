# Helm chart reference

The `kap` Helm chart installs the platform: the custom resource definitions,
the controller with its admission webhooks, the server with the records API,
and the web console. Optional parts add a PostgreSQL instance for evaluation,
Prometheus Operator resources, Grafana dashboards and the Tetragon node agent.

The platform is installed once per cluster. Its webhooks, API service, cluster
roles and service names are fixed, so a second release of the chart conflicts
with the first.

## Install

Releases publish the chart to the GitHub Container Registry as an OCI artifact
signed with cosign:

```sh
helm install kap oci://ghcr.io/minhquang02/charts/kap \
  --version 0.12.0 --namespace kap-system --create-namespace
```

To install the chart of the `main` branch, which runs the images of the latest
commit, from a checkout:

```sh
helm install kap charts/kap --namespace kap-system --create-namespace \
  --set image.tag=main
```

The chart's own pods follow the `restricted` Pod Security Standard. Enforce it
on the release namespace:

```sh
kubectl label namespace kap-system pod-security.kubernetes.io/enforce=restricted
```

Namespaces of governed agents must allow the `privileged` level, because the
injected init container needs the `NET_ADMIN` capability; see
[Pod Security Standards](injection.md#pod-security-standards).

Verify the signature of a chart version before installing it:

```sh
cosign verify ghcr.io/minhquang02/charts/kap:0.12.0 \
  --certificate-identity-regexp 'https://github.com/MinhQuang02/kube-agent-platform/.github/workflows/release.yaml@.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The images of a release are signed in the same way, and carry an SBOM and
build provenance attestations:

```sh
for image in controller server sidecar init console node-agent; do
  cosign verify "ghcr.io/minhquang02/kap-$image:0.12.0" \
    --certificate-identity-regexp 'https://github.com/MinhQuang02/kube-agent-platform/.github/workflows/release.yaml@.*' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
done
```

## Database

Runs and steps are recorded in PostgreSQL. Without a database the server still
distributes configurations and enforces policies, but the records API serves
nothing, audit chains are not kept and enforced budgets block model calls.

For production, store the connection string of a managed or operator-run
PostgreSQL in a Secret and reference it:

```sh
kubectl -n kap-system create secret generic kap-database \
  --from-literal=url='postgres://kap:<password>@db.example.com:5432/kap?sslmode=verify-full'
helm upgrade --install kap ... --set server.database.existingSecret=kap-database
```

The server limits how long its sessions stay idle in a transaction to 15 seconds,
so that a server that was lost with its node does not keep locks that the other
replicas need. To use another value, set `idle_in_transaction_session_timeout` in
the connection string, or for the database user. Connection attempts end after 10
seconds unless `connect_timeout` is set.

For evaluation, `postgres.enabled=true` deploys a single PostgreSQL instance
with a generated password. Its data is lost with its pod unless
`postgres.persistence.enabled=true`.

## Web console

The console's Service is of type `ClusterIP`. Reach it with
`kubectl port-forward`, or expose it through an Ingress with
`console.ingress.enabled=true` and `console.ingress.host`, served over TLS with
`console.ingress.tlsSecretName`. Behind an authenticating proxy, set
`console.auth=header`; see the [console reference](console.md#authentication).

## Monitoring

| Values | Creates |
|---|---|
| `metrics.serviceMonitor.enabled=true` | ServiceMonitors for the controller and the server |
| `metrics.podMonitor.enabled=true` | A PodMonitor for the sidecars in the pods of all agents |
| `metrics.prometheusRule.enabled=true` | The PrometheusRule with the platform's recording rules and alerts |
| `dashboards.enabled=true` | ConfigMaps with the Grafana dashboards, labeled for the Grafana dashboard sidecar |
| `controller.prometheusRuleLabels` | Labels of the PrometheusRules that the controller generates for service level objectives |

Set `metrics.*.labels` to the labels that your Prometheus selects, and bind the
Prometheus service account to the `kap-metrics-reader` ClusterRole. See the
[metrics reference](metrics.md).

Runs are exported as OpenTelemetry traces to `server.tracing.endpoint`.
Further `OTEL_*` variables, such as headers with credentials, come from the
Secret named by `server.tracing.existingSecret`; see the
[tracing reference](tracing.md).

## Runtime events

`nodeAgent.enabled=true` deploys the node agent as a DaemonSet in
`nodeAgent.namespace`, which the chart creates with the `privileged` Pod
Security level, and the TracingPolicy that it reports. Tetragon must run in the
cluster with JSON export to `nodeAgent.exportFile`; see the
[runtime events reference](runtime-events.md).

## Values

| Value | Default | Description |
|---|---|---|
| `image.registry` | `ghcr.io/minhquang02` | Registry of the platform's images. |
| `image.tag` | the chart's `appVersion` | Tag of the platform's images. |
| `image.pullPolicy` | `IfNotPresent` | Pull policy of the platform's images and the injected containers. |
| `imagePullSecrets` | `[]` | Secrets to pull the platform's images with. |
| `crds.install` | `true` | Install and upgrade the CRDs. |
| `crds.keep` | `true` | Keep the CRDs, and every Agent and policy, when the release is uninstalled. |
| `controller.replicas` | `1` | Replicas of the controller; they elect a leader and all serve the webhooks. |
| `controller.logLevel` | `info` | `debug`, `info` or `error`. |
| `controller.sidecar.logLevel` | `info` | Log level of injected sidecars. |
| `controller.sidecar.excludeOutboundPorts` | `[]` | TCP ports that governed pods reach without the sidecar. |
| `controller.sidecar.excludeOutboundCIDRs` | `[]` | Networks that governed pods reach without the sidecar. |
| `controller.prometheusRuleLabels` | `{}` | Labels of the PrometheusRules generated for SLOs. |
| `webhooks.excludedNamespaces` | `[]` | Namespaces skipped by the webhooks, besides `kube-system` and the release namespace. |
| `webhooks.timeoutSeconds` | `10` | Timeout of the admission webhooks. |
| `server.replicas` | `2` | Replicas of the server. |
| `server.podDisruptionBudget.enabled` | `true` | Keep `minAvailable` replicas during voluntary disruptions. |
| `server.database.existingSecret` | `""` | Secret with the PostgreSQL connection string. |
| `server.database.secretKey` | `url` | Key of the connection string. |
| `server.retention` | `720h` | How long runs and steps are kept. |
| `server.redactPatterns` | `[]` | RE2 regular expressions of content that is not recorded for any agent, in addition to credentials. See [Recorded content](recorded-content.md#redaction). |
| `server.auditCheckpointInterval` | `5m` | How often the heads of audit chains are signed. |
| `server.anomalyDetection.enabled` | `true` | Report [anomalies](../concepts.md#anomalies) of agents. |
| `server.anomalyDetection.window` | `336h` | Period of recent history that agents are compared with. |
| `server.anomalyDetection.learningPeriod` | `72h` | How long an agent must have been active before a new access is reported. |
| `server.anomalyDetection.minRuns` | `20` | Recent runs an agent needs before its runs are compared. |
| `server.anomalyDetection.factor` | `3` | Multiple of the 95th percentile of recent runs from which on a run is reported. |
| `server.quarantineOnBypass` | `true` | Quarantine agents whose sidecar detects traffic around it. |
| `server.tracing.endpoint` | `""` | OTLP/HTTP endpoint for traces of runs. |
| `server.tracing.existingSecret` | `""` | Secret with further `OTEL_*` variables. |
| `console.enabled` | `true` | Deploy the web console. |
| `console.auth` | `token` | `token` or `header`. |
| `console.sessionTTL` | `8h` | How long a sign-in lasts. |
| `console.insecureCookies` | `false` | Allow session cookies over plain HTTP on hosts other than localhost. |
| `console.service.type` | `ClusterIP` | Type of the console's Service. |
| `console.ingress.enabled` | `false` | Create an Ingress for the console. |
| `postgres.enabled` | `false` | Deploy PostgreSQL for evaluation. |
| `postgres.persistence.enabled` | `false` | Store PostgreSQL's data in a PersistentVolumeClaim. |
| `metrics.serviceMonitor.enabled` | `false` | Create ServiceMonitors. |
| `metrics.podMonitor.enabled` | `false` | Create the PodMonitor of the sidecars. |
| `metrics.prometheusRule.enabled` | `false` | Create the PrometheusRule. |
| `dashboards.enabled` | `false` | Create the Grafana dashboard ConfigMaps. |
| `nodeAgent.enabled` | `false` | Deploy the Tetragon node agent. |

Every component also accepts `resources`, `nodeSelector`, `tolerations`,
`affinity`, `priorityClassName`, `podAnnotations` and `extraArgs`; see
[values.yaml](../../charts/kap/values.yaml) for the complete list.

The defaults are sufficient for about 1,000 agents; see
[sizing](../performance.md#sizing) for larger fleets.

The garbage collector of each component keeps its memory below 90% of the memory
limit of its container. Set `GOMEMLIMIT` in `server.extraEnv` to use another value
for the server.

## Upgrade

`helm upgrade` updates the CRDs together with the platform, unless
`crds.install=false`. With `crds.install=false`, apply the `crds.yaml` manifest
attached to the release before upgrading the chart:

```sh
kubectl apply --server-side -f https://github.com/MinhQuang02/kube-agent-platform/releases/download/v0.12.0/crds.yaml
```

Since v0.11.0, resources are [stored in `v1beta1`](versions.md#stored-version); the
controller moves existing ones after the upgrade. `v1alpha1` is deprecated, but still
served, so manifests continue to work. You can
[roll back](../operations/runbook.md#rolling-back) to v0.10, but not to an older release.

The certificates and keys that the controller generates,
the serving certificate, the console's session key and the audit signing key,
are kept across upgrades.

## Uninstall

```sh
helm uninstall kap --namespace kap-system
```

The CRDs remain, and with them every Agent, policy and budget, unless the chart
was installed with `crds.keep=false`. Delete them explicitly to remove all
platform resources:

```sh
kubectl delete crd agents.kap.dev agentrevisions.kap.dev agenttasks.kap.dev \
  agentpolicies.kap.dev agentbudgets.kap.dev modelproviders.kap.dev \
  toolservers.kap.dev identityproviders.kap.dev
```

Delete the Agents before the CRDs while the controller still runs, so that it
removes their workloads and finalizers.

The Secrets and ConfigMaps that the controller creates in the release
namespace, `kap-tls`, `kap-server-ca`, `kap-console-session`, `kap-audit-key`
and `kap-audit-public-keys`, are not part of the release and remain after
uninstalling. Keep `kap-audit-key` and `kap-audit-public-keys` as long as
audit chains signed with them must be verified; delete the namespace to remove
the rest.
