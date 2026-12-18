# 0008. Budget ledger with leases

- Status: Proposed
- Date: 2026-12-18

## Context

Budgets limit the combined spending of many agents, whose requests are handled
by many sidecars concurrently. Checking a central counter before every model
call adds latency to the request path and makes the server a single point of
failure for all agents.

## Decision

The server keeps the authoritative ledger for each budget and period. A sidecar
acquires a lease, a pre-authorized amount of a budget, and spends it locally.
When a lease runs low the sidecar acquires another; unused amounts are returned
when the lease expires. Lease sizes shrink as a budget approaches its limit.
Actual costs are committed to the ledger asynchronously from step events.

## Consequences

- Model calls do not wait for the server in the common case.
- Concurrent sidecars can overshoot a budget by at most the outstanding lease
  amounts, which shrink near the limit.
- If the server is unavailable, sidecars continue within their current leases
  and then deny calls that require budget.
