# 0019. Human approval of tool calls

- Status: Accepted
- Date: 2026-12-26

## Context

Some operations of an agent are acceptable only case by case: a refund above
a threshold, a production deployment, a message to every customer. Deny rules
cannot express "allowed if a person agrees", and leaving such operations to
the agent's own code would make the control depend on the agent's
cooperation, which the platform does not assume
([ADR 0002](0002-govern-agents-as-opaque-workloads.md)). The decision must be
enforced where the operation happens, it must not let an agent approve itself,
and it must leave a record that can be audited.

Agents are opaque: the platform cannot pause their code. It can only delay
the answer to a request. Tool clients have timeouts, often a minute or less,
while people may take much longer to decide.

## Decision

**A rule action.** `RequireApproval` joins `Deny` and `Audit` as an action of
AgentPolicy rules, with the same matching and CEL conditions. It applies to
tool calls only: tool calls are discrete operations with arguments a person
can judge, and the MCP transport can keep a request open, while holding model
calls or egress connections would break them. `Deny` takes precedence, and in
`DryRun` policies the action is only recorded. A rule sets the timeout
(10 seconds to 24 hours, 10 minutes by default) and may restrict the
reviewers to users or groups.

**Held in the sidecar.** The sidecar holds a matching call, requests an
approval from the server and waits for the decision. If the agent accepts an
event stream, the sidecar starts one at once and sends comments, and
progress notifications when the request has a progress token, so that idle
and request timeouts do not end the wait. An approved call is forwarded once.
A denied, expired or canceled call is answered with an error tool result that
gives the reason to the agent's model. If the server cannot be reached, the
call is denied.

**One approval per call, shared by retries.** An approval identifies the
agent, the run, the tool and the arguments in canonical form. When an agent
gives up waiting, its approval stays pending, and a retry of the same call in
the same run waits on it instead of asking reviewers again. When the run ends,
approvals that are still pending are canceled, because no call can use them. An approval
allows exactly one execution: the sidecar marks it used before it forwards
the call. A denial answers retries until the approval's timeout passes, so
that an agent cannot flood reviewers by retrying. An approved call must be
executed within the timeout after the decision.

**Stored with the records.** Approvals are rows in PostgreSQL next to runs and
steps ([ADR 0007](0007-store-runs-outside-etcd.md)), not Kubernetes objects:
they are created at the rate of tool calls and carry arguments that may be
large or sensitive. They are served as `approvals.records.kap.dev`
([ADR 0012](0012-records-api-aggregation.md)) and decided with the
`approvals/approval` subresource, like the approval of certificate signing
requests. Deciding requires `update` on that subresource in the namespace,
membership in the reviewers of every matching rule that lists reviewers, and
an identity other than the service account of the agent's pod. The server
resolves the rules, timeout and reviewers from the AgentPolicies it reads,
not from the sidecar's report.

**Waiting across replicas.** Sidecars long-poll the server. A decision may be
recorded on any replica, so each replica polls the store once a second for
the approvals its sidecars wait on, and also records expirations. Requests
and outcomes are events on the Agent and metrics, and each held call's step
records its approval, so the decision is part of the run's audit chain.

**Notifications.** Rules may name webhooks, configured with Secrets in the
policy's namespace, that the server notifies when it holds a call and when
the approval is decided, expires or is canceled. The replica that records an
event delivers its notification asynchronously, so that a slow receiver does
not delay the agent, and retries it. The JSON body carries the Approval and a
`text` field that chat incoming webhooks display, and is signed with
HMAC-SHA256 when the webhook has a signing key. Arguments are sent only to
webhooks that include them.

## Consequences

- Sensitive tool calls can be delegated to agents without granting them
  unconditionally, and every such call has a recorded reviewer.
- Approval requests record the call's arguments regardless of the agent's
  payload capture mode, since reviewers decide on them.
- Agents wait while a call is held. Task deadlines and run limits keep
  running, and approval timeouts should be shorter than the task's.
- Approval needs the database; without it, held calls are denied.
- Reviewers learn about pending approvals from webhook notifications, the
  console, `kubectl kap approvals`, events and the `kap_approvals_pending`
  metric.
- The server makes outbound requests to the URLs of webhooks, which policy
  authors choose. It refuses loopback and link-local addresses and does not
  follow redirects.

## Alternatives considered

- Denying the call with an approval ID and letting the agent retry later
  works for clients without long requests, but makes every agent implement
  retries and gives reviewers no request to wait on. The design keeps this
  path: a retry after the agent stopped waiting joins the approval.
- An Approval custom resource would give watches and kubectl verbs, but puts
  high-volume, argument-carrying objects in etcd and makes their retention
  and audit independent of the runs they belong to.
- Approving in the agent through an SDK would expose the decision to the
  agent's code and could not govern agents the platform does not control.
- Approving whole runs or time windows instead of single calls is coarser
  than reviewers can judge, and would allow calls with arguments no one saw.
