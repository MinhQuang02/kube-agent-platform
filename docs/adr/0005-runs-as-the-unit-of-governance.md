# 0005. Runs as the unit of governance

- Status: Accepted
- Date: 2026-12-18

## Context

Most failures of agents in production happen within a single execution: a loop
that repeats a tool call, an execution that consumes far more tokens than
expected, or a manipulated execution that calls unexpected tools. Limits keyed
by API key or by agent cannot stop one execution without affecting all others,
and investigations need everything one execution did in one place.

## Decision

A run is one execution of an agent, and it is the unit to which limits,
kill switches and recording apply:

- `Task` and `Scheduled` agents: each pod executes one run, identified by the
  pod UID.
- `Service` agents: each inbound request is a run. The sidecar creates a run ID
  and propagates it through W3C trace context headers. Outbound requests are
  attributed through the propagated headers, or to the single active request
  when the agent handles requests sequentially.

Per-run limits cover steps, tool calls, tokens, cost, duration and repeated
identical tool calls. When a limit is reached, further requests of the run are
rejected.

## Consequences

- Runaway executions are stopped individually and early.
- Requests of a service agent that cannot be attributed to a run are governed by
  agent-level controls only.
- Run state lives in the sidecar for the duration of the run, so limits are
  enforced without a network round trip.
