# 0008. Budget ledger with leases

- Status: Accepted
- Date: 2026-12-19

## Context

Budgets limit the combined spending of many agents, whose requests are handled
by many sidecars concurrently. Checking a central counter before every model
call adds latency to the request path and makes the server a single point of
failure for all agents.

## Decision

The server keeps the authoritative ledger of each budget, subject and period in
PostgreSQL. The subject is empty for budgets shared by their agents, and the
agent's name for per-agent budgets.

A sidecar holds a lease of every budget that applies to its agent. The lease
allocates the pod a cumulative amount of the budget for the current period, and
the sidecar admits model calls locally while its consumption stays below the
allocation. Whenever it renews a lease, the sidecar reports its cumulative
consumption in the period. The server records the highest consumption reported
by each pod, so a renewal that is retried after a failure is counted once, and
allocates a further amount:

- the amount available is the limit minus the consumption of all pods and the
  unused allocations of other pods whose leases have not expired;
- the grant is an eighth of the available amount, at least 0.1% and at most 5%
  of the limit, and never more than is available, so grants shrink as the
  budget approaches its limit;
- when nothing is available, the budget is exhausted for the period.

Leases expire two minutes after their last renewal, which returns the unused
allocation of pods that disappear; sidecars renew a lease when it is about to
expire, when less than a quarter of the last grant remains, and every ten
seconds while they consume. A stopping sidecar releases its leases with its
final consumption. Allocations are serialized per ledger with a row lock.

The server reports usage in the AgentBudget status, sets the `Exhausted`
condition and raises an Event once per period for the highest alert threshold
crossed.

## Consequences

- Model calls do not wait for the server while their lease lasts.
- A budget can be exceeded by at most the cost of the calls that each sidecar
  admits before it learns that its allocation is spent: one call per sidecar
  for sequential agents.
- If the server or the database is unavailable, sidecars continue within their
  current allocations and then deny model calls of enforced budgets.
- Enforced budgets require a database; without one, they deny model calls.
- Consumption reported by a pod is trusted. A compromised pod can under-report
  its own consumption, but cannot report consumption for another agent, and
  its steps are recorded independently.

## Alternatives considered

- A distributed exhaustion flag computed from recorded steps needs no leases,
  but lets every sidecar spend freely until the flag propagates, so overshoot
  grows with the number of pods and the propagation delay.
- Reserving an estimated cost before each call requires knowing the output
  length in advance and adds a server round trip to every call.
