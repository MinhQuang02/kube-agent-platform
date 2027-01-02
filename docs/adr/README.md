# Architecture decision records

An architecture decision record (ADR) captures a significant design decision,
its context and its consequences. Records are immutable once accepted; a
decision that changes is superseded by a new record.

| ADR | Title | Status |
|---|---|---|
| [0001](0001-record-architecture-decisions.md) | Record architecture decisions | Accepted |
| [0002](0002-govern-agents-as-opaque-workloads.md) | Govern agents as opaque workloads | Accepted |
| [0003](0003-sidecar-data-plane.md) | Sidecar data plane with transparent interception | Accepted |
| [0004](0004-keyless-model-and-tool-access.md) | Keyless model and tool access | Accepted |
| [0005](0005-runs-as-the-unit-of-governance.md) | Runs as the unit of governance | Accepted |
| [0006](0006-capabilities-and-cel-guardrails.md) | Capabilities and CEL guardrails | Accepted |
| [0007](0007-store-runs-outside-etcd.md) | Store runs and steps outside etcd | Accepted |
| [0008](0008-budget-ledger-with-leases.md) | Budget ledger with leases | Accepted |
| [0009](0009-tamper-evident-audit-log.md) | Tamper-evident audit log | Accepted |
| [0010](0010-configuration-distribution.md) | Configuration distribution by authenticated long polling | Accepted |
| [0011](0011-runs-api-authorization.md) | Authorize the runs API with Kubernetes RBAC | Superseded by 0012 |
| [0012](0012-records-api-aggregation.md) | Serve recorded data through API aggregation | Accepted |
| [0013](0013-run-traces.md) | Export runs as OpenTelemetry traces from the server | Accepted |
| [0014](0014-slo-rules.md) | Generate the rules of agent SLOs as PrometheusRules | Accepted |
| [0015](0015-access-graphs.md) | Compute agent access graphs from declarations, RBAC and recorded use | Accepted |
| [0016](0016-runtime-events.md) | Record runtime events observed by Tetragon through a node agent | Accepted |
| [0017](0017-web-console.md) | Serve the web console as a credential-forwarding client of the Kubernetes API | Accepted |
| [0018](0018-agent-identity-tokens.md) | Identity tokens for tool servers | Accepted |
| [0019](0019-human-approval-of-tool-calls.md) | Human approval of tool calls | Accepted |
| [0020](0020-anomaly-detection.md) | Anomaly detection from agents' own history | Accepted |
| [0021](0021-agent-to-agent-calls.md) | Govern calls between agents over A2A | Accepted |
| [0022](0022-delegated-user-identity.md) | Act for users with exchanged tokens | Accepted |
| [0023](0023-agent-revisions.md) | Roll out agents as revisions | Accepted |
| [0024](0024-rollout-gates.md) | Decide rollouts by the runs of the candidate | Accepted |
| [0025](0025-warm-pools.md) | Execute tasks in sandboxes that wait for them | Accepted |
| [0026](0026-model-fallback.md) | Replace models when a budget runs low | Accepted |
| [0027](0027-runs-per-pod.md) | Limit the runs that a pod works on | Accepted |
| [0028](0028-api-versions.md) | Serve v1beta1 and v1alpha1 with one schema | Accepted |
| [0029](0029-stored-version-migration.md) | Migrate stored objects in the controller | Accepted |
| [0030](0030-policy-simulation.md) | Simulate policies with recorded requests | Accepted |
| [0031](0031-redaction.md) | Redact recorded content in the server | Accepted |

## Template

```markdown
# NNNN. Title

- Status: Proposed | Accepted | Superseded by NNNN
- Date: YYYY-MM-DD

## Context

## Decision

## Consequences

## Alternatives considered
```
