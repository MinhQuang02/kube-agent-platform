# 0006. Capabilities and CEL guardrails

- Status: Accepted
- Date: 2026-12-18

## Context

Authorization must be deny-by-default, readable by the teams that own agents and
by security teams, fast enough to run on every request, and analyzable so that
the platform can answer which agents can reach a given model, tool or host.

## Decision

Authorization has two layers:

1. **Capabilities** in the Agent spec grant access to model providers (and
   optionally specific models), tool servers (and optionally specific tools) and
   egress hosts. Anything not granted is denied.
2. **Guardrails** in AgentPolicy resources restrict granted requests. A rule
   matches requests by operation and target patterns and may add a condition in
   the Common Expression Language (CEL) over the agent, the run and the request.
   Rule actions are `Deny` and `Audit`; policies run in `Enforce` or `DryRun`
   mode. Any matching enforced `Deny` rule denies the request.

Conditions that fail to evaluate are treated as matching, so a `Deny` rule fails
closed. Conditions are compiled once and evaluated with a cost limit.

## Consequences

- The structured parts of grants and rules can be analyzed statically to compute
  access graphs; CEL conditions are treated as possibly matching in that
  analysis.
- CEL is already used for validation in Kubernetes, so its syntax is familiar to
  cluster operators, and it evaluates in microseconds.
- Policies cannot grant access that the Agent spec does not grant, which keeps
  the grant for each agent in one place.

## Alternatives considered

- **A general-purpose policy language such as Rego.** It is more expressive but
  harder to learn, slower to evaluate on the request path, and harder to analyze
  statically.
- **A dedicated authorization language with an entity model.** It offers strong
  analysis, but the available Go implementation was less complete and the
  language is less familiar to Kubernetes users.
