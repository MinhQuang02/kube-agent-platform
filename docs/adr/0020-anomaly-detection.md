# 0020. Anomaly detection from agents' own history

- Status: Accepted
- Date: 2026-12-26

## Context

Capabilities and guardrails state what an agent may do. Within those bounds, a
compromised or malfunctioning agent can still behave in ways it never did: use
a granted tool for the first time after a prompt injection, or make ten times
as many calls because an upstream service changed. Operators of many agents
cannot declare expected behavior for each of them, and alert thresholds that
fit one agent are wrong for the next.

The platform already records every step and the totals of every run
([ADR 0007](0007-store-runs-outside-etcd.md)), and maintains the daily use of
models, tools and hosts for access graphs
([ADR 0015](0015-access-graphs.md)). What is missing is a comparison of an
agent with its own past whose results people can check.

## Decision

**Two deterministic comparisons.** An anomaly is one of:

- *NewAccess*: an allowed use of a model, tool or host that the agent did not
  use within the window, 14 days by default, or, with runtime events
  ([ADR 0016](0016-runtime-events.md)), the execution of a program or the access
  to a watched file it did not touch. The agent must have been active, and
  observed at runtime for programs and files, for a learning period of three
  days. Kinds of targets of which the agent uses a hundred or more are not
  compared, since another one is ordinary. Observed connections are left out:
  they carry IP addresses, which change without the agent's doing.
- *RunOutlier*: a run whose cost, tokens, model calls, tool calls, egress
  connections, denials or duration reaches three times the 95th percentile of
  the agent's recent runs. The baseline is the last 500 runs that ended within
  the window, and at least 20. Fixed floors keep small totals from being
  reported when the baseline is near zero.

Each anomaly states the value, the baseline and the number of runs compared,
so that a person can judge it without knowing a model's internals.

**Detected when steps are recorded.** Detection runs in the transaction that
records a batch of steps. The lock on the agent's audit chain
([ADR 0009](0009-tamper-evident-audit-log.md)) already serializes the batches
of an agent, so concurrent replicas neither miss nor repeat an anomaly, and
the anomaly is stored if and only if the steps are. The bound on the baseline
keeps the cost of the comparison independent of an agent's volume.

**Signals, not enforcement.** Anomalies never deny a request. They are stored
in PostgreSQL, served as `anomalies.records.kap.dev`, and reported as events on
the Agent and in the `kap_anomalies_total` metric, on which an alert of
severity `info` is defined.

**Configured for the platform.** The window, learning period, minimum number of
runs and factor are flags of the server. Detection can be turned off.

## Consequences

- Agents are monitored for changes of behavior without configuration.
- Extending an agent's grants and using them is reported as new access. This is
  a change of behavior that reviewers of the change expect.
- Agents with fewer than 20 recent runs have no run outliers, and new agents
  report no new access for the learning period. An agent that misbehaves from
  its first day is not detected; its grants, limits and budgets bound it.
- Slow drift is not reported, since the baseline moves with the agent.
- Recording a batch that ends runs costs one more query over at most 500 rows
  per agent.

## Alternatives considered

- Statistical or learned models can find subtler deviations, but need training
  data and tuning per agent, and their results are hard to explain during an
  incident. Recorded steps can be exported to such systems.
- Prometheus rules can compare rates with their past, but metrics carry neither
  runs nor individual tools and hosts, whose cardinality would be too high.
- A periodic job over the recorded steps would keep recording cheaper, but
  report later, need leader election and have to track what it already
  compared.
- Quarantining agents automatically on an anomaly would turn false positives
  into outages. Operators can automate a response from the alert or the event.
