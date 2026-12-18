# 0002. Govern agents as opaque workloads

- Status: Accepted
- Date: 2026-12-18

## Context

AI agents are built with many frameworks and SDKs, in several languages, and new
ones appear frequently. Organizations run agents they wrote, agents from vendors
and agents deployed by other tooling. Controls that depend on a particular
framework or runtime only cover a subset of these agents.

## Decision

The platform governs agents as opaque containerized workloads. It does not
provide a framework or SDK for writing agents and does not require one. Agents
are declared with the `Agent` resource either as a pod template that the
platform deploys (managed mode) or as a label selector over pods deployed by
other tooling (attach mode).

Workloads are classified by mode (`Service`, `Task`, `Scheduled`) because the
mode determines how executions are delimited into runs and which Kubernetes
workload the platform manages.

## Consequences

- Every agent receives the same controls regardless of how it is built.
- The platform observes agents through their traffic and runtime behavior. It
  cannot see an agent's internal reasoning unless the agent exports it, for
  example through OpenTelemetry.
- An optional SDK may later enrich run boundaries and semantics, but no
  control may depend on it.

## Alternatives considered

- **Providing an agent runtime and defining agents declaratively (prompt, model,
  tools).** This gives deep visibility but covers only agents written for that
  runtime and couples governance to one programming model.
- **An in-process governance library.** It sees the most context, but it relies
  on every agent integrating it correctly and cannot constrain an agent that
  does not.
