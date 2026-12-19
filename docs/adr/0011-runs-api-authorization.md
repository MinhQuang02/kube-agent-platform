# 0011. Authorize the runs API with Kubernetes RBAC

- Status: Superseded by [0012](0012-records-api-aggregation.md)
- Date: 2026-12-19

## Context

Recorded runs reveal what agents did, including the models, tools and hosts
they used and, when payload capture is enabled, prompts and tool arguments.
Access to runs must follow the same boundaries as access to the agents
themselves, and administrators should not have to maintain a second
permission system for the platform.

## Decision

The server's runs API accepts the bearer tokens that the Kubernetes API server
accepts and authenticates them with the TokenReview API. It authorizes each
request with the SubjectAccessReview API against the `runs` subresource of
agents in the `kap.dev` group: listing the runs of a namespace requires the
`list` verb on `agents/runs` in that namespace, and reading a run requires the
`get` verb on `agents/runs` for the run's agent. Decisions are cached for ten
seconds.

The platform's aggregated ClusterRoles grant `agents/runs` to the built-in
`view`, `edit` and `admin` roles, so users who can read an agent can read its
runs.

## Consequences

- Access to runs is configured with ordinary Role and ClusterRole rules, and
  can be granted per agent with `resourceNames`.
- Revoking a user's access takes effect within the cache period.
- Every authorization decision costs a request to the API server unless it is
  cached; the cache bounds the load created by clients that poll.
- Clients send their API server token to the platform server. The server only
  reviews it; it neither stores nor forwards tokens.

## Alternatives considered

- An aggregated API server registered through an APIService would let clients
  use kubectl directly, but requires front-proxy authentication, discovery and
  OpenAPI support, and couples the availability of the API server's discovery
  to the platform server.
- A separate user and permission model in the server would duplicate RBAC and
  drift from it.
