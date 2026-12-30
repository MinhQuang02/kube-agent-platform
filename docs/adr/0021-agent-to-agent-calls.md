# 0021. Govern calls between agents over A2A

- Status: Accepted
- Date: 2026-12-26

## Context

Agents delegate work to other agents, most commonly over the Agent2Agent (A2A)
protocol. To the platform, such a call is an egress connection to a host name:
the caller's timeline shows a connection without a message, the callee's run
has no link to the run that caused it, and policies cannot tell a delegation
from any other request. Three problems follow:

- **Runaway delegation.** Agents that call each other can loop indefinitely
  while each of them stays within its own run limits, because every call starts
  a new run.
- **Confused deputies.** An agent without access to a tool can ask an agent
  that has it. The callee cannot tell on whose behalf it acts.
- **Unattributed cost and actions.** The question which user request led to an
  action three agents further cannot be answered from the records.

## Decision

**Both sides declare the relationship.** The caller's Agent lists the agents it
may call in `spec.agents`. The callee's Agent declares its A2A endpoint in
`spec.a2a` and admits callers there: every agent of its own namespace by
default, or exactly the listed namespaces and agents. A grant without the
callee's admission has no effect, so an administrator of one namespace cannot
grant access to an agent of another.

**Calls go through the caller's sidecar.** It serves
`/a2a/<agent>` as a reverse proxy to the callee, like it serves tool servers.
The agent card is relayed with its interface URLs rewritten to the proxy, so
that A2A clients that discover the endpoint from the card stay on the governed
path. Sending a message is a new operation, `AgentCall`, with its own step
kind, match criterion and condition variables. Requests that manage existing
tasks are relayed without a step. Methods the sidecar does not know are treated
as `AgentCall`, so that an extension method cannot be used to avoid a rule.

**The caller's identity travels with the call.** The caller's sidecar attaches
a token issued by the platform server ([ADR 0018](0018-agent-identity-tokens.md))
with the callee as its audience. The callee's sidecar verifies it, removes it
from the request and tells the agent who calls in the `X-Kap-Caller` header,
which it removes from any other request. The token names the caller's run, the
run at the root of the delegation and its depth. Tokens issued for tool servers
lack this information and are not accepted, because the owner of a tool server
chooses the audience of its tokens. With
`spec.a2a.agentsOnly`, the callee's sidecar rejects requests without a valid
token of an admitted agent.

**A run knows what caused it.** A call starts a run of the callee with its own
ID, limits and budget. The run records its parent run, the root run and its
depth, taken from the verified token only. Policies can refer to them as
`run.depth` and `run.caller`, so an agent can be allowed fewer actions when it
acts for another agent than when it acts for a user. An agent that does not
propagate its run ID can make requests that belong to any of the runs it works
on. Such a request is evaluated with the longest chain among them: a loop across
agents always has several runs of an agent in progress, and would otherwise
reset its own depth.

**Delegation is bounded by default.** A call that would start a run deeper than
`spec.limits.maxDelegationDepth` of the caller is denied. The limit is 8 unless
declared, unlike other run limits, which are unset by default: no single
agent's owner can see a loop that spans agents, and legitimate chains are
short. Loop detection also counts messages with the same content to the same
agent.

**Runs follow A2A tasks.** An A2A agent may answer a message with a task that it
continues in the background. The callee's sidecar keeps the run open until a
response reports a final state of the task. Later messages of the task belong to
the same run if the same run of the caller sent them. A message of another run
starts a new run, because a run has one parent and the request behind the
message is a different one.

## Consequences

- One query returns the tree of runs that a request caused, across agents and
  namespaces, with the cost of each.
- The caller's sidecar parses messages and buffers them up to the limit of
  request bodies. Responses are streamed.
- A rewritten agent card no longer matches its signatures, so they are removed.
  Clients that require signed cards must trust the platform instead.
- The gRPC interface of A2A is not proxied; it is removed from relayed cards.
- Agents outside the cluster, and agents without `spec.a2a`, are reached as
  before, as egress to their host.
- Callee-side verification applies to pods whose sidecar knows A2A. Pods
  created by earlier versions must be recreated before `agentsOnly` protects
  them.

## Alternatives considered

- Recognizing A2A in intercepted egress traffic would need no configuration,
  but cannot see into TLS connections and would tie authorization to host names
  instead of agents.
- A separate resource for callable agents, like ToolServer, duplicates what the
  Agent already identifies and allows the two to diverge.
- Continuing the caller's run in the callee would give a delegation a single
  ID, but would mix the limits, budgets and audit chains of agents with
  different owners.
- Trusting run IDs in headers or baggage for the parent link needs no token,
  but lets any client of an agent claim to act for another agent.
