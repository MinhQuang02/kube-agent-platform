# 0014. Generate the rules of agent SLOs as PrometheusRules

- Status: Accepted
- Date: 2026-12-19

## Context

Teams that operate agents want objectives such as "99.5% of model calls
succeed" or "99% of runs cost less than $0.50" and to be alerted when they are
at risk, not every time a threshold is crossed. The server already exposes the
metrics that such objectives need, labeled by namespace and agent. Writing
correct burn rate alerts by hand for every agent is error-prone, and the alerts
must follow the agent's lifecycle.

## Decision

Agents declare SLOs in `spec.slos`, and the controller generates a
PrometheusRule per agent.

- **Indicators.** A closed set of indicators maps to the platform's metrics:
  availability and latency of model or tool calls, denials, tool errors and run
  cost. Latency and run cost thresholds are limited to histogram bucket
  boundaries, validated by the API server, so every indicator is exact.
- **Rules.** For every SLO the rule group records the error ratio over the
  windows of the alerts, the error ratio over the SLO window, the objective and
  the remaining error budget, with the labels `namespace`, `agent` and `slo`.
  Missing series of bad events count as zero, so ratios exist as soon as there
  are events.
- **Alerts.** Multi-window, multi-burn-rate alerts with two severities: 2% and
  5% of the budget consumed in 1h and 6h are critical, 10% in 1d and 3d are
  warnings, each confirmed by a short window. Burn rates scale with the SLO
  window, are at least 1, and pairs that could never fire are omitted.
- **Placement.** The PrometheusRule is created in the agent's namespace and
  owned by the agent, so it is removed with the agent and Prometheus
  instances that enforce a namespace label on rules apply it unchanged.
- **Optional dependency.** The controller manipulates PrometheusRules as
  unstructured objects and discovers the API at reconciliation. Without the
  Prometheus Operator the agent reports `SLORulesReady=False` and the
  controller checks again periodically.
- **Testing.** A golden rule file of every indicator is unit tested with
  promtool in CI.

## Consequences

- SLOs are versioned with the agent and need no separate tool.
- The rule evaluation cost grows with the number of SLOs: seven windowed
  ratios per SLO, the longest over three days.
- Thresholds between bucket boundaries are not expressible; changing the
  buckets of the histograms is a breaking change for SLOs.
- Edits made directly to a generated PrometheusRule are overwritten at the
  next reconciliation of the agent.

## Alternatives considered

- A separate SLO resource would allow objectives across agents but duplicates
  the agent's identity and lifecycle for the common case of one agent.
- Delegating to an SLO generator such as Sloth or Pyrra requires another
  operator and generic queries that do not know the platform's metrics.
- Evaluating SLOs in the server would duplicate Prometheus and its alerting
  pipeline.
