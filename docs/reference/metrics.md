# Metrics reference

The server derives Prometheus metrics from the step events that sidecars
report. The controller exposes the standard controller-runtime metrics, and the
sidecar of each pod metrics of its capacity.

## Endpoints

| Component | Service | Port | Path |
|---|---|---|---|
| Server | `kap-server-metrics` | `9090` (`metrics`) | `/metrics` |
| Controller | `kap-controller-metrics` | `8443` (`metrics`) | `/metrics` |

Both endpoints are served over HTTPS and require a bearer token of an identity
that is allowed to `get` the non-resource URL `/metrics`. The `kap-metrics-reader`
ClusterRole grants this permission; bind it to the service account of your
Prometheus:

```sh
kubectl create clusterrolebinding prometheus-kap-metrics \
  --clusterrole=kap-metrics-reader \
  --serviceaccount=monitoring:prometheus-k8s
```

The sidecar serves its metrics over HTTP on port `15020` (`kap-admin`) of the agent's pod
at `/metrics`, without authentication. They contain no names and no content of requests.

The server runs several replicas and each receives the events of some
sidecars, so aggregate agent metrics with `sum` across instances.

## Agent metrics

All agent metrics carry the `namespace` and `agent` labels.

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_steps_total` | Counter | `kind`, `decision` | Governed requests by kind (`ModelCall`, `ToolCall`, `AgentCall`, `Egress`) and decision (`allowed`, `denied`). |
| `kap_denials_total` | Counter | `kind`, `source` | Denied requests by the layer that denied them: `Capability`, `Policy`, `Limit`, `AgentState`, `Budget`, `Approval` or `User`. |
| `kap_step_duration_seconds` | Histogram | `kind` | Duration of allowed model, tool and agent calls, including the upstream response. |
| `kap_model_tokens_total` | Counter | `provider`, `model`, `type` | Tokens of model calls by type: `input`, `cached_input`, `cache_write`, `output`. |
| `kap_model_cost_dollars_total` | Counter | `provider`, `model` | Cost of model calls in US dollars, computed from the ModelProvider's pricing. |
| `kap_model_fallbacks_total` | Counter | `provider`, `requested_model`, `budget` | Allowed model calls for which a [budget replaced](../concepts.md#model-fallback) the requested model. The other metrics count these calls under the model that was called. |
| `kap_tool_call_errors_total` | Counter | `server`, `tool` | Tool calls whose result reported an error. |
| `kap_step_errors_total` | Counter | `kind` | Allowed model, tool and agent calls that failed upstream with a 5xx status or a connection failure. |
| `kap_runs_completed_total` | Counter | | Completed runs that made at least one governed request, allowed or denied. |
| `kap_run_cost_dollars` | Histogram | | Cost of completed runs in US dollars. |
| `kap_run_steps` | Histogram | | Number of steps of completed runs. |
| `kap_agent_last_event_timestamp_seconds` | Gauge | | Time of the most recent step event of the agent. |
| `kap_runtime_events_total` | Counter | `kind` | [Runtime events](runtime-events.md) observed in the agent's containers: `ProcessExec`, `NetworkConnect`, `FileAccess`. They are not counted in `kap_steps_total`. |

Requests denied before they reach an upstream, and egress connections, are not
included in `kap_step_duration_seconds`.

## Sidecar metrics

Each sidecar reports on its own pod. The PodMonitor of the platform adds the `namespace`,
`pod` and `agent` labels. The metrics of runs and requests exist for Service agents only;
see [runs per pod](../concepts.md#runs-per-pod).

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_sidecar_build_info` | Gauge | `version` | Always 1. Shows pods that still run the sidecar of an earlier version after an upgrade. |
| `kap_sidecar_buffered_steps` | Gauge | | Steps that wait for their delivery to the server. |
| `kap_sidecar_lost_steps_total` | Counter | | Steps that are missing from the records, because the buffer was full or the server rejected them. |
| `kap_sidecar_runs_in_progress` | Gauge | | Runs that the pod works on. |
| `kap_sidecar_max_runs` | Gauge | | Runs that the pod may work on at a time. Absent without `spec.concurrency`. |
| `kap_sidecar_waiting_requests` | Gauge | | Requests that wait for the pod to finish a run. |
| `kap_sidecar_request_wait_seconds` | Summary | | Number of requests given to the agent and the time that they waited, as `_count` and `_sum`. |
| `kap_sidecar_requests_rejected_total` | Counter | `reason` | Requests rejected because the pod works on as many runs as it may: after `maxWait` (`timeout`), or at once (`queue_full`). |

## Server metrics

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_server_connected_sidecars` | Gauge | | Sidecars that wait for a change of their configuration at this instance. |
| `kap_server_requests_total` | Counter | `route`, `code` | Requests answered by route, such as `/v1/sidecar/events`, and status code. The code is `499` if the client left before the response. |
| `kap_server_request_duration_seconds` | Histogram | `route` | Duration of requests, without those that wait for a change. |

## Budget metrics

When the server is connected to a database, it exposes the usage of every
AgentBudget in the current period. The `dimension` label is `cost` (US dollars)
or `tokens`; `subject` is empty for shared budgets and the agent's name for
per-agent budgets.

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_budget_usage` | Gauge | `namespace`, `budget`, `subject`, `dimension` | Usage in the current period. |
| `kap_budget_limit` | Gauge | `namespace`, `budget`, `subject`, `dimension` | Limit per period; `subject` is empty. |

Every server replica exposes the same values, so aggregate them with `max`.

## Approval metrics

When the server is connected to a database, it reports the tool calls held for
[approval](policy.md#approvals):

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_approval_requests_total` | Counter | `namespace`, `agent` | Tool calls held for approval; retries that join a request are not counted. |
| `kap_approval_decisions_total` | Counter | `namespace`, `agent`, `state` | Outcomes of approval requests: `Approved`, `Denied`, `Expired` or `Canceled`. |
| `kap_approval_wait_seconds` | Histogram | `state` | Time from the request of an approval to its outcome. |
| `kap_approvals_pending` | Gauge | `namespace`, `agent` | Tool calls awaiting a decision. |
| `kap_approval_notifications_total` | Counter | `result` | Notifications of approvals to webhooks: `delivered`, `failed` or `dropped`. |

Counters and the histogram are counted by the replica that recorded each
event, so aggregate them with `sum`; every replica exposes the same pending
counts, so aggregate those with `max`.

## Score metrics

When the server is connected to a database, it reports the
[evaluation scores](../concepts.md#evaluation-scores) of runs:

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_run_score` | Histogram | `namespace`, `agent`, `score` | Recorded scores, from 0 to 1; `score` is the name of the score. |

A score that replaces another is counted again. Each score is counted by the replica
that recorded it, so aggregate with `sum`.

## Rollout metrics

For agents with a [rollout](../concepts.md#revisions-and-rollouts):

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_agent_rollout` | Gauge | `namespace`, `agent`, `phase` | 1 for the current phase of the agent's rollout: `Progressing`, `AwaitingPromotion`, `Replacing`, `Complete` or `Rejected`. |
| `kap_agent_rollout_gate` | Gauge | `namespace`, `agent`, `gate` | Outcome of each gate of a rollout in progress: 1 if the candidate passes it, 0 if it fails it, -1 while it is undecided. |

Every replica of the server reports the same values, so aggregate with `max`.

## Anomaly metrics

When the server is connected to a database and
[anomaly detection](../concepts.md#anomalies) is enabled:

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_anomalies_total` | Counter | `namespace`, `agent`, `type` | Behavior that deviates from the agent's recent history: `NewAccess` or `RunOutlier`. |

## Isolation metrics

The server counts reports of sidecars that detected a container of their pod
reaching the network around them (see
[traffic around the sidecar](injection.md#traffic-around-the-sidecar)):

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_bypass_detections_total` | Counter | `namespace`, `agent` | Reports of sockets that a container opened as the sidecar's user. |

Each report is counted by the server replica that received it, so aggregate
with `sum`.

## Runtime event metrics

The server counts runtime events from node agents that it did not record:

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_runtime_events_rejected_total` | Counter | `reason` | Rejected runtime events: `unknown_pod`, `unknown_agent`, `other_node`, `unknown_container` or `invalid_kind`. |

Node agents expose their own metrics on port `9090`; see the
[runtime events reference](runtime-events.md#node-agent).

## Trace export metrics

When traces are exported (see the [tracing reference](tracing.md)):

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_trace_spans_exported_total` | Counter | | Spans exported to the OTLP endpoint. |
| `kap_trace_spans_dropped_total` | Counter | `reason` | Spans dropped because the queue was full (`queue_full`) or the export failed (`export_failed`). |

## Example queries

Hourly spend per agent:

```promql
sum by (namespace, agent) (rate(kap_model_cost_dollars_total[1h])) * 3600
```

Share of an agent's requests denied by guardrail policies:

```promql
sum by (namespace, agent) (rate(kap_denials_total{source="Policy"}[15m]))
/
sum by (namespace, agent) (rate(kap_steps_total[15m]))
```

Budgets above 90% of their cost limit:

```promql
max by (namespace, budget, subject) (kap_budget_usage{dimension="cost"})
  / on (namespace, budget) group_left
max by (namespace, budget) (kap_budget_limit{dimension="cost"}) > 0.9
```

Share of an agent's capacity in use:

```promql
sum by (namespace, agent) (kap_sidecar_runs_in_progress)
/
sum by (namespace, agent) (kap_sidecar_max_runs)
```

Pods whose sidecar is older than the platform, here 0.10.0:

```promql
kap_sidecar_build_info{version!="0.10.0"}
```

Median cost per run:

```promql
histogram_quantile(0.5, sum by (namespace, agent, le) (rate(kap_run_cost_dollars_bucket[1h])))
```

## Recording rules and alerts

On clusters that run the Prometheus Operator, `config/prometheus` provides
ServiceMonitors for the controller and the server, a PodMonitor for the sidecars and a
PrometheusRule:

```sh
kubectl apply -k config/prometheus
```

| Rule | Description |
|---|---|
| `kap:agent_model_cost_dollars:rate1h` | Cost per second of each agent, averaged over one hour. |
| `kap:agent_denial_ratio:rate15m` | Share of each agent's requests that were denied. |
| `kap:agent_tool_error_ratio:rate15m` | Share of each agent's allowed tool calls that returned errors. |
| `kap:agent_model_latency_seconds:p95_15m` | 95th percentile duration of each agent's model calls. |

| Alert | Fires when |
|---|---|
| `KapAgentDenialRateHigh` | More than 20% of an agent's requests are denied for 15 minutes. |
| `KapAgentToolErrorRateHigh` | More than 25% of an agent's tool calls fail for 15 minutes. |
| `KapAgentModelLatencyHigh` | The 95th percentile model call duration exceeds one minute for 15 minutes. |
| `KapAgentRunLimitsExceeded` | More than five requests of an agent are denied by run limits within 15 minutes. |
| `KapAgentAtCapacity` | The pods of an agent have rejected requests for ten minutes because they work on as many runs as they may. |
| `KapStepsLost` | Steps of an agent could not be recorded within the last ten minutes. |
| `KapBudgetNearlyExhausted` | A budget's usage exceeds 90% of its limit in the current period. |
| `KapSidecarBypassDetected` | A sidecar reported traffic around it within the last ten minutes. |
| `KapAgentAnomaly` | An anomaly of an agent was detected within the last 15 minutes. |
| `KapApprovalsExpiring` | An approval request of an agent expired without a decision within the last hour. |
| `KapApprovalNotificationsFailing` | A notification of an approval to a webhook failed or was dropped within the last 15 minutes. |
| `KapAgentRolloutRejected` | The revision of an agent's spec was rejected, and the agent runs an earlier one. |
| `KapServerRequestsFailing` | More than 5% of the requests of a route of the server fail for ten minutes. |
| `KapServerDown` | No server instance has been scraped successfully for five minutes. |

Adjust the thresholds to your agents by copying the rule file, or declare
service level objectives per agent, for which the controller generates rules
and burn rate alerts; see the [SLO reference](slos.md).

The ServiceMonitor of the server sets `honorLabels: true`, because agent
metrics carry the agent's namespace in the `namespace` label.

The PodMonitor selects pods in every namespace. Prometheus needs permission to list pods
there, and network policies must admit it to port `15020` of the agents' pods.

## Dashboards

`config/grafana` provides three Grafana dashboards as ConfigMaps with the
`grafana_dashboard` label, which the dashboard sidecar of the Grafana Helm
chart, as deployed by kube-prometheus-stack, loads into the folder named by the
`grafana_folder` annotation:

| Dashboard | Content |
|---|---|
| KAP / Fleet | Active agents, requests, denials and cost of all agents; top agents by cost, denials and runtime events; token use and cost by model; budget usage; remaining SLO error budgets; pending approvals, approval decisions and the time to decision; anomalies by type and agent. Series link to the agent dashboard. |
| KAP / Agent | One agent: requests by kind and decision, denials by layer, latency, upstream and tool errors, tokens and cost by model, runs in progress and rejected requests, run cost and steps per run, SLO error budgets and burn rates, runtime events. |
| KAP / Platform | Health of the platform: controller and server availability, reconciliations, admission webhook requests and latency, trace export, rejected runtime events, memory and CPU. |

Apply them to a namespace that the sidecar watches, and set the dashboard
sidecar's `folderAnnotation` to `grafana_folder` to file them in a folder:

```sh
kubectl apply --server-side -k config/grafana
```

The dashboards select the Prometheus data source with a variable and expect
the ServiceMonitors of `config/prometheus`, whose jobs are
`kap-server-metrics` and `kap-controller-metrics`.
