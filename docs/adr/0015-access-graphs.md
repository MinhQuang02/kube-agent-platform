# 0015. Compute agent access graphs from declarations, RBAC and recorded use

- Status: Accepted
- Date: 2026-12-19

## Context

Security teams ask two questions about a fleet of agents: what can a given
agent reach, and which agents can reach a given tool, host or secret. The
answer spans several sources: the agent's capability grants, the credentials
of the model providers and tool servers it may use, the secrets mounted into
its pods, and the RBAC permissions of their service accounts. Grants that are
never used, requests that are repeatedly denied and grants of whole scopes
indicate where an agent's access should change.

## Decision

The server computes an access graph per agent on request and serves it as the
`agentaccesses` resource of the `records.kap.dev` API.

- **Declared access** comes from the Agent, its ModelProviders and
  ToolServers, the pod template of managed agents and the running governed
  pods, and the roles and bindings that apply to the pods' service accounts.
  Bindings labeled as Kubernetes defaults are excluded, so that permissions
  every user holds do not appear on every agent. The graph is computed from
  the server's informer caches, so it reflects the cluster's current state.
- **Observed access** is a daily total per agent and target (model, tool or
  host) maintained when steps are recorded, with the allowed requests and the
  requests denied by capabilities or policies. Denials by limits, budgets or
  the agent's state are not access decisions and are not counted.
- **Findings** compare both: grants unused during the observation period
  (reported only for agents older than the period), denied requests, with or
  without a covering grant, and grants of all models, tools or secrets of a
  scope.
- **Reverse queries** are field selectors on the list: `reaches.*` evaluates
  declared access, with the same pattern semantics as the sidecar, and
  `uses.*` evaluates observed access.
- **Authorization.** Access graphs disclose secret names and RBAC rules, so
  the aggregated `edit` and `admin` roles grant them, like audit chains.

## Consequences

- One request answers what an agent can reach and why, without querying
  RBAC objects, pods and platform resources separately.
- The server watches roles and bindings cluster-wide, which costs memory
  proportional to the cluster's RBAC objects.
- Reverse queries compute the graph of every agent in scope; lists of
  thousands of agents take longer than other records API requests.
- Declared access is an upper bound: guardrail policies may deny requests
  that grants allow, which appears as denials in the observed access.
- RBAC permissions apply only when the pods mount a service account token;
  the graph does not inspect token mounting.

## Alternatives considered

- Materializing access graphs as custom resources would duplicate RBAC and
  pod state in etcd and require keeping them current on every change.
- Evaluating reachability with SubjectAccessReviews would require one review
  per agent and secret, and cannot enumerate what an agent can reach.
