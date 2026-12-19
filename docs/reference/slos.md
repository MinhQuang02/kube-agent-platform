# Service level objectives reference

An agent declares service level objectives (SLOs) in `spec.slos`. Each SLO sets
a target for the proportion of good events of an indicator over a rolling
window. When the Prometheus Operator is installed, the controller turns the
SLOs of every agent into a PrometheusRule with recording rules for the error
ratio and the remaining error budget, and multi-window, multi-burn-rate alerts.

```yaml
apiVersion: kap.dev/v1alpha1
kind: Agent
metadata:
  name: support-assistant
spec:
  # ...
  slos:
    - name: availability
      indicator: Availability
      target: "99.5"
    - name: latency
      indicator: Latency
      target: "95"
      threshold: 10s
      windowDays: 7
    - name: run-cost
      indicator: RunCost
      target: "99"
      threshold: "0.5"
```

## Fields

| Field | Description |
|---|---|
| `name` | Identifies the SLO within the agent; a DNS label. |
| `indicator` | What the SLO measures; see [Indicators](#indicators). |
| `target` | The objective, as a percentage of good events greater than 0 and less than 100, with up to four decimals, for example `"99.5"`. |
| `windowDays` | The rolling period over which the SLO is evaluated, from 1 to 90 days. Default: 28. |
| `threshold` | For `Latency`, the duration within which a call is good. For `RunCost`, the cost in US dollars at or below which a run is good. Required for these indicators and invalid for the others. |
| `operation` | For `Availability` and `Latency`, whether the SLO measures `ModelCall` (default) or `ToolCall` steps. |

An agent declares at most 16 SLOs.

## Indicators

| Indicator | Good events | Events | Metrics |
|---|---|---|---|
| `Availability` | Allowed calls that did not fail upstream with a 5xx status or a connection failure | Allowed model or tool calls | `kap_step_errors_total`, `kap_steps_total` |
| `Latency` | Allowed calls that completed within the threshold | Allowed model or tool calls | `kap_step_duration_seconds` |
| `Denials` | Requests that were not denied | All model calls, tool calls and egress connections | `kap_steps_total` |
| `ToolErrors` | Allowed tool calls whose result did not report an error | Allowed tool calls | `kap_tool_call_errors_total`, `kap_steps_total` |
| `RunCost` | Completed runs that cost at most the threshold | Completed runs | `kap_run_cost_dollars` |

Latency and run cost are measured with histograms, so thresholds are limited
to their bucket boundaries:

- `Latency`: `10ms`, `50ms`, `100ms`, `250ms`, `500ms`, `1s`, `2.5s`, `5s`,
  `10s`, `30s`, `1m`, `2m`;
- `RunCost`: `0.0001`, `0.001`, `0.01`, `0.05`, `0.1`, `0.25`, `0.5`, `1`,
  `2.5`, `5`, `10`, `25`.

The API server rejects other values.

## Generated rules

The controller creates the PrometheusRule `<agent>-slos` in the agent's
namespace, owned by the agent, with one rule group per SLO. It updates the rule
when the SLOs change and deletes it when the agent has no SLO left. The
`SLORulesReady` condition of the agent reports the outcome; its reason is
`PrometheusOperatorNotInstalled` while the PrometheusRule API is not available,
in which case the controller checks again every ten minutes.

All series have the labels `namespace`, `agent` and `slo`:

| Recording rule | Description |
|---|---|
| `kap:slo_error_ratio:rate5m`, `rate30m`, `rate1h`, `rate2h`, `rate6h`, `rate1d`, `rate3d` | Proportion of bad events over the window. |
| `kap:slo_error_ratio:window` | Proportion of bad events over the SLO window. |
| `kap:slo_objective:ratio` | The target as a ratio, with the `indicator` and `window` labels. |
| `kap:slo_error_budget_remaining:ratio` | Proportion of the error budget left over the SLO window: 1 when no bad event occurred, 0 when the budget is spent, negative when it is overspent. |

## Alerts

The `KapAgentErrorBudgetBurn` alert fires when the error budget is consumed
faster than sustainable over both a long and a short window. The short window
makes the alert resolve soon after the problem stops. For each pair of windows
the alert threshold is the error ratio at which the given proportion of the
error budget is consumed within the long window:

| Severity | Long window | Short window | Budget consumed | Burn rate (28-day window) |
|---|---|---|---|---|
| `critical` | 1h | 5m | 2% | 13.44 |
| `critical` | 6h | 30m | 5% | 5.6 |
| `warning` | 1d | 2h | 10% | 2.8 |
| `warning` | 3d | 6h | 10% | 1 |

The burn rate is the multiple of the rate that would consume the budget exactly
over the SLO window, so it scales with `windowDays`; it is at least 1, because
burning more slowly never exhausts the budget. Pairs whose threshold would be
an error ratio of 1 or more, which low targets produce, are omitted. Alerts
carry the `severity`, `slo` and `indicator` labels, and wait two minutes before
firing.

## Prometheus configuration

- **Rule selection.** The Prometheus instance must select the generated
  PrometheusRules with its `ruleSelector` and `ruleNamespaceSelector`. Add the
  labels its rule selector requires, for example `release: prometheus` for the
  kube-prometheus-stack chart, with the controller flag
  `--prometheus-rule-labels=release=prometheus`.
- **Namespace label.** Agent metrics carry the agent's namespace in the
  `namespace` label, so the ServiceMonitor of the server in
  `config/prometheus` sets `honorLabels: true`. Prometheus instances that set
  `enforcedNamespaceLabel` restrict the rules of each namespace to that
  namespace's agents, which the generated rules already select.

## Example queries

Remaining error budget of every SLO of a namespace:

```promql
kap:slo_error_budget_remaining:ratio{namespace="team-support"}
```

SLOs that have spent more than half of their budget, with their targets:

```promql
kap:slo_error_budget_remaining:ratio < 0.5
  and on (namespace, agent, slo) kap:slo_objective:ratio
```
