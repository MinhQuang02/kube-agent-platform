# 0022. Act for users with exchanged tokens

- Status: Accepted
- Date: 2026-12-31

## Context

A service agent answers requests of many users, but calls tools with one
credential. A tool server that holds data with per-user permissions, such as a
customer database or a document store, then has two choices: it trusts the agent
with the data of every user, or it cannot be offered to the agent at all. With the
first, a user who persuades the agent, or a document that injects a prompt, reaches
data that the user may not see. The agent becomes a confused deputy, and the
tool server's audit log names the agent instead of the person.

[Identity tokens](0018-agent-identity-tokens.md) tell a tool server which agent
calls it, not for whom. The agent could pass the user's identity as an argument, but
agents are untrusted ([ADR 0002](0002-govern-agents-as-opaque-workloads.md)): a
manipulated agent would name any user it likes.

Organizations already have an OpenID Connect provider that authenticates their
users, and OAuth 2.0 Token Exchange (RFC 8693) lets a service trade the token of a
user for one that is limited to another service.

## Decision

**A namespaced IdentityProvider.** It names the issuer of the users' tokens, the
claims with a user's name and groups, and the OAuth client that exchanges tokens.
It is namespaced like ModelProviders and ToolServers, because what the identity
provider permits the client to request bounds what the agents of the namespace can
do for their users.

**The sidecar authenticates the user of each inbound request.** An agent opts in
with `spec.users`. The sidecar verifies the token of a request with the published
keys of the provider: signature, issuer, audience and lifetime. It removes the token
from the request, and tells the agent the user's subject in the `X-Kap-User` header,
which it removes from any other request. A request with an invalid token is rejected
even if users are optional, so that a client notices that it is not authenticated.

**A run belongs to one user.** The user of the request that starts a run is the
user of the run until it ends. A request that names a run of another user, or a run
without a user, is rejected: otherwise anyone who learns the ID of a run could act
with its user's identity, or lend their own to the work of somebody else.

**Tools receive exchanged tokens, never the user's own.** A ToolServer opts in with
`spec.userToken`, which names the audience, resource or scopes to request. For each
call the sidecar exchanges the token of the run's user and adds the result to the
request. The token that the user sent to the agent leaves the pod only toward the
identity provider. Passing it on would let every tool server act as the user
against the agent and all others that accept the same audience.

**A call without a user is denied.** Such a tool server is never called with the
identity of the agent alone. The call must name its run. The sidecar attributes other
requests to the only run in progress, which is good enough for limits and records, but
not for an identity: an agent that finishes the work of one user after it answered
would continue it with the identity of the next. A call that is held for approval is
exchanged after the decision, and its approval is not used up if the exchange fails.

**Calls between agents carry the user along.** If the called agent authenticates
users with the same issuer, the caller's sidecar exchanges the token for the first
audience of the called agent, whose sidecar verifies it like any other token of a
user. The identity therefore survives a chain of agents, and the identity provider
decides about every hop.

**Policies can refer to the user** as `run.user.id`, `run.user.name`,
`run.user.issuer` and `run.user.groups`. The user is recorded with the steps of the
run; groups are not recorded, and neither are tokens.

**The sidecar verifies and exchanges, not the platform server.** URLs of the
identity provider are declared by tenants, and the server would have to connect to
them from the platform's network. In the sidecar, the requests leave from the
tenant's own pod, the tokens of users do not pass through a shared component, and the
agent keeps working while the server is unavailable. The secret of the OAuth client
reaches the sidecar with its configuration, like the credentials of model providers,
and never reaches the agent.

## Consequences

- Tool servers can enforce the permissions of the user with standard token
  verification, and their audit logs name the person.
- A compromised agent can act only for the users whose requests it is serving, and
  only toward the tool servers and with the scopes that the exchange permits. It can
  still confuse the users it serves at the same time, because it chooses which run a
  call names.
- An agent must propagate the run ID to the calls of tool servers with
  `spec.userToken`, as OpenTelemetry instrumentation does with baggage. Calls that do
  not are denied with a message that says so.
- Access ends when the user's token expires. Long tasks, and calls that wait long for
  approval, need tokens that live long enough, or a request with a newer token for the
  same run.
- The first call of a user to a tool server waits for the identity provider. The
  sidecar keeps exchanged tokens in memory for their lifetime, and verification keys
  while the provider is unavailable.
- Only signed tokens (JWT) are supported. Providers that issue opaque access tokens
  need another token format for the agent's audience.
- Task and Scheduled agents receive no requests and therefore have no users.
- Sidecars of earlier versions do not know users. The server withholds tool servers
  with `spec.userToken` from them, so that they deny the calls.

## Alternatives considered

- **Passing the user's token through** needs no exchange, but gives every tool server
  a token that is valid elsewhere. The MCP specification forbids it for this reason.
- **A `user` claim in the platform's identity tokens** would spare the exchange. The
  platform would vouch for a user that only the sidecar has seen, and tool servers
  would have to trust the platform instead of the organization's identity provider.
- **Exchanging tokens in the platform server** keeps the client secret in one place, at
  the cost of a component that connects to URLs of tenants and handles the tokens of
  all users.
- **A cluster-scoped IdentityProvider** would avoid repeating the issuer in every
  namespace, but all tenants would share one OAuth client and its permissions.
- **Sending an actor token** that names the agent, as RFC 8693 allows, is not
  supported uniformly by identity providers. The agent is identified by the OAuth
  client, and to the tool server by an identity token in a header of its own.
- **Falling back to a token of the client** for calls outside a user's run would turn
  a missing user into broader access.
