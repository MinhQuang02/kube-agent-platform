# 0026. Replace models when a budget runs low

- Status: Accepted
- Date: 2026-12-31

## Context

A budget that is exhausted blocks the model calls of its agents until the period ends.
That bounds the cost, but it also stops agents that people depend on, often in the
middle of a period and without a warning to the agents themselves. Most providers offer
a smaller model that costs a fraction of the one an agent normally uses and is good
enough to keep the agent working. Teams want to continue on that model when a budget
runs low instead of raising the limit or stopping the work.

An agent cannot do this alone: it does not know the budget, which other agents share,
and not every framework can change the model while it runs.

## Decision

**A budget names replacements for models.** `spec.modelFallback` lists, per model
provider, which models are replaced with which other model of the same provider, from a
percentage of the limit on. It is independent of `onExhausted`, which still decides what
happens at the limit.

**The sidecar replaces the model in the request body.** It is where the request is
authorized, credentials are added and usage is measured, so the replacement takes effect
for every framework, and the cost of the call is computed from the pricing of the model
that was called. Every spelling of the model field is removed from the body, so that an
upstream server cannot read another model than the one that was authorized.

**The replacement needs the same permissions as a request of the agent.** The requested
model is authorized first and the replacement after it. A denied replacement denies the
call: continuing on the requested model would ignore what the budget demands, and
calling a model that the agent is not granted would turn a budget into a way to extend
capabilities. Since that would surface only when the budget runs low, the controller
checks the grants of the selected agents and the pricing of the replacement in advance
and reports problems in the budget's `Ready` condition.

**The sidecar decides from the usage that the server reports with each lease.** The
grant of a lease carries the usage of all pods and the limit. The sidecar adds what the
pod consumed since then. The model call does not wait for the server, a single pod
switches exactly at the threshold, and usage of other pods is seen at the next renewal.

**Steps record the requested model and the budget** next to the model that was called.
Anomaly detection does not report the first use of a model that a budget chose.

## Consequences

- Agents keep working near the limit at a lower cost, without a change to the agent.
- The behavior of an agent can change within a run. The step, the span, a metric and the
  condition `FallbackActive` make that visible.
- Parameters that the replacement does not support make the provider reject the call.
  The platform forwards them unchanged, since it cannot know them for all models.
- Embedding models are excluded, because vectors of different models are not comparable.
- A fallback to a model of another provider is not supported. It would require another
  API or other credentials, and models of the same name may differ.
- Sidecars of earlier versions ignore the fallback until their pods are replaced. They
  still enforce the limit.
