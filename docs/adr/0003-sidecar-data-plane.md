# 0003. Sidecar data plane with transparent interception

- Status: Accepted
- Date: 2026-12-18

## Context

Controls must apply to every model call, tool call and network connection of an
agent, and the agent must not be able to bypass them. The data plane must also
attribute each request to an agent and a run precisely.

## Decision

Each governed pod runs a data plane proxy as a native sidecar container
(Kubernetes 1.33+). An init container installs iptables rules in the pod's
network namespace that redirect all inbound and outbound TCP traffic to the
sidecar, excluding only the sidecar's own user ID. The sidecar recovers the
original destination with `SO_ORIGINAL_DST`.

Admission webhooks reject agent containers that could undo or evade the
redirection: containers running as the sidecar's user ID, with the `NET_ADMIN`
or `NET_RAW` capabilities, privileged containers, host networking and a shared
process namespace.

The data plane is implemented in Go so that it shares code, such as the policy
engine and cost accounting, with the control plane.

## Consequences

- The sidecar knows exactly which pod sends each request. For task and scheduled
  agents this identifies the run without any agent cooperation.
- Inbound requests of service agents also pass through the sidecar, which lets it
  create run IDs per request.
- The init container needs `NET_ADMIN`, which conflicts with the `restricted` Pod
  Security Standard for the init container itself. A CNI plugin that installs the
  rules from the node can remove this requirement later.
- Compatibility of iptables redirection with sandboxed runtimes must be verified
  for each runtime. gVisor is covered by the end-to-end tests and needs raw
  sockets enabled in its configuration; see
  [Sandboxed runtimes](../reference/injection.md#sandboxed-runtimes). Kata
  Containers has not been verified.
- Each pod pays the memory and latency overhead of a proxy. Budgets that span
  pods still require a central ledger (see ADR 0008).

## Alternatives considered

- **A shared gateway with NetworkPolicy restricting agent egress to the
  gateway.** It is simpler to operate and uses only standard Kubernetes
  primitives, but attributing requests to pods and runs requires source address
  mapping or credentials, and inbound request tracking is not possible.
- **A sidecar without redirection.** NetworkPolicy applies to whole pods, not
  containers, so it cannot force an agent container through a sidecar in the
  same pod. The agent could connect directly.
