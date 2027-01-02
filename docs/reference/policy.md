# Policy reference

This page specifies how Kube Agent Platform authorizes the requests of an agent.

## Request kinds

| Operation | Issued when the agent | Target identifier |
|---|---|---|
| `ModelCall` | calls a model through a ModelProvider | `<provider>/<model>` |
| `ToolCall` | calls a tool on a ToolServer | `<server>/<tool>` |
| `AgentCall` | sends a message to another agent over A2A | `<namespace>/<agent>` |
| `Egress` | opens a direct outbound connection | host name |

## Evaluation order

For every request:

1. **Capabilities.** The request must be granted by the Agent spec
   (`spec.models`, `spec.tools`, `spec.agents`, `spec.egress`). Otherwise it is
   denied and no policy is evaluated.
2. **Guardrails.** Every rule of every AgentPolicy that selects the agent is
   evaluated. A rule matches when its `match` criteria and its `when` condition
   both match the request.
3. **Decision.** The request is denied if at least one matching rule has the
   `Deny` action and belongs to a policy in `Enforce` mode. Otherwise, a tool
   call that matching rules with the `RequireApproval` action of policies in
   `Enforce` mode select is held until a reviewer approves it. Otherwise the
   request is allowed.

All matching rules are recorded with the decision, including `Audit` rules and
rules of policies in `DryRun` mode, so their effect can be reviewed before they
are enforced.

## AgentPolicy

```yaml
apiVersion: kap.dev/v1beta1
kind: AgentPolicy
metadata:
  name: guardrails
spec:
  agentSelector:            # empty selects every Agent in the namespace
    matchLabels:
      tier: production
  mode: Enforce             # or DryRun
  rules:
    - name: no-destructive-tools
      action: Deny          # or Audit, or RequireApproval
      match:
        operations: ["ToolCall"]
        tools: ["*/delete_*"]
      message: Destructive operations require a human operator.
```

### Actions

| Action | Effect when the rule matches in an enforced policy |
|---|---|
| `Deny` | The request is denied with the rule's message. |
| `Audit` | The request is allowed; the match is recorded with the step. |
| `RequireApproval` | The tool call is held until a reviewer approves it; see [Approvals](#approvals). |

In a `DryRun` policy, every action only records the match.

### Match criteria

Empty fields match any value; all non-empty fields must match.

| Field | Matches |
|---|---|
| `operations` | the request kind |
| `models` | glob patterns against `<provider>/<model>`; only model calls can match |
| `tools` | glob patterns against `<server>/<tool>`; only tool calls can match |
| `agents` | glob patterns against `<namespace>/<agent>` of the called agent; only agent calls can match |
| `hosts` | host patterns for egress; only egress requests can match |

In glob patterns, `*` matches any sequence of characters, including `/`, and `?`
matches one character. Host patterns are exact names, or `*.example.com` to
match any subdomain of `example.com` (but not `example.com` itself).

### Conditions

The optional `when` field is a [CEL](https://cel.dev) expression that must
evaluate to a boolean. It can reference these variables:

| Variable | Fields |
|---|---|
| `agent` | `name`, `namespace`, `mode`, `labels` |
| `run` | `id`, `steps`, `toolCalls`, `tokens`, `cost` (US dollars), `elapsedSeconds`, `depth`, `caller.namespace`, `caller.agent`, `user.id`, `user.name`, `user.issuer`, `user.groups` |
| `request` | `operation`, `model.provider`, `model.name`, `tool.server`, `tool.name`, `tool.arguments`, `agent.namespace`, `agent.name`, `agent.method`, `agent.message`, `agent.text`, `egress.host`, `egress.port` |

`run` describes the run *before* the request is executed. Fields of request
kinds other than the current one are present with empty values. CEL string,
list and set extensions are available.

`run.depth` is the number of agent calls that led to the run: 0 for a run that a
user, a task or a schedule started, and one more than the caller's for a run
that another agent's call started. `run.caller` names that agent, and its fields
are empty otherwise. `request.agent.message` is the A2A message as decoded JSON,
and `request.agent.text` the text of its parts, separated by newlines.

`run.user` is the [user](../concepts.md#acting-for-users) that the run acts for: `id`
is the subject of the user's token, and `name` and `groups` have the values of the
claims that the IdentityProvider names. Without a user, or if the request cannot be
attributed to the run of a user, the fields are empty and `groups` is an empty list.
Write rules so that they deny unless the user is known to be permitted, rather than
rules that list the users to deny.

Examples:

```cel
// Only allow issues in the OPS project.
request.tool.arguments.project != "OPS"

// Restrict an expensive model to the start of a run.
run.cost > 0.25

// Apply a rule to non-production agents only.
agent.labels["tier"] != "production"

// Do not delete anything on behalf of another agent.
run.depth > 0 && request.tool.name.startsWith("delete_")

// Only managers may have the agent issue refunds.
request.tool.name == "refund" && !("managers" in run.user.groups)

// Keep internal ticket numbers from an agent of another team.
request.agent.namespace == "partners" && request.agent.text.matches("INT-[0-9]+")

// Guard against missing arguments explicitly.
has(request.tool.arguments.priority) && request.tool.arguments.priority == "P1"
```

### Evaluation errors

A condition that fails to evaluate, for example because it accesses a tool
argument that is not present, is treated as **matching**. For `Deny` rules this
means the request is denied, so that a broken or incomplete condition never
silently allows a request the rule was meant to block. The decision reason
includes the evaluation error. Use `has()` to handle optional arguments.

Conditions are compiled when the policy is created or updated. A policy with a
condition that does not compile reports `Ready=False` with reason `InvalidRule`
and names the failing rule in the condition message. Each condition has a
bounded evaluation cost.

## Testing a policy

Before a policy is applied, it can be evaluated against the requests that agents made in
the past:

```sh
kubectl kap policy simulate -f guardrails.yaml --since 168h
```

The web console does the same on the page of the policy, with *Simulate a change*.

The result counts the requests whose outcome would have been another: requests that the
policy would have denied or held for approval, and requests that the policy of the same
name denied or held and the new version would not have. The
[plugin reference](kubectl-plugin.md#kubectl-kap-policy-simulate-policy) shows an example,
and the [records API](api.md#simulate-a-policy) has the same result for other clients.

The simulated policy is evaluated as if it were enforced, whatever its mode, in place of
the policy with its name. The decisions of all other policies, limits and budgets are taken
from the records. Three kinds of values may be missing from the records, and a request
whose outcome depends on one of them is reported as undetermined:

| Value | When it is not recorded |
|---|---|
| `request.tool.arguments`, `request.agent.message`, `request.agent.text` | The agent's `spec.observability.payloadCapture` is not `Full`, or the payload exceeds 64 KiB. Single values are missing if they were [redacted](recorded-content.md#redaction). |
| `run.user.groups` | The run acts for a user. |
| `run.steps`, `run.toolCalls`, `run.tokens`, `run.cost`, `run.elapsedSeconds` | The run started before the simulated period. |

A simulation is an estimate of what the policy does:

- It uses the current labels of agents.
- An agent whose request is denied may continue differently than it did. The requests that
  followed are evaluated as they were made.
- The totals of a run are computed from its recorded steps. They can differ slightly from
  those that the sidecar had when requests overlapped.

To observe a policy with all values and without an effect on agents, apply it in `DryRun`
mode instead. Its matches are recorded with the steps.

## Approvals

A rule with the `RequireApproval` action applies to tool calls only: it must
set `match.tools`, or `match.operations` to `[ToolCall]`. A condition that
fails to evaluate holds the call, like it denies requests for `Deny` rules.

```yaml
- name: production-deploys
  action: RequireApproval
  match:
    tools: ["deploy/*"]
  when: request.tool.arguments.environment == "production"
  message: Production deployments need the approval of a release manager.
  approval:
    timeout: 1h             # 10s to 24h; default 10m
    reviewers:              # optional
      - kind: Group         # or User
        name: release-managers
    webhooks:               # optional, up to 4
      - urlSecretRef:
          name: release-notifications
          key: url
        signingKeySecretRef:  # optional
          name: release-notifications
          key: signing-key
```

| Field | Meaning |
|---|---|
| `approval.timeout` | How long the call waits for a decision before it expires and is denied. An approved call must also be executed within this duration after the approval. |
| `approval.reviewers` | Users or groups, as authenticated by the Kubernetes API server, who may decide. Empty allows every user authorized to update `approvals/approval` in the namespace. |
| `approval.webhooks` | Endpoints notified of the approvals of the rule; see [Approval notifications](#approval-notifications). |
| `message` | Shown to reviewers with the approval. |

When several `RequireApproval` rules match a call, one approval covers all of
them: the shortest timeout applies, and a reviewer must be listed by every rule
that lists reviewers. A `Deny` rule that matches the same call takes
precedence, and the call is denied without an approval.

An approval identifies the call by the agent, the run, the tool and the
arguments. It allows exactly one execution of that call. Requests for the same
call while an approval is in effect share it: a pending approval is waited on,
an approved one is used, and a denied one denies the retry, until the
approval's timeout passes.

Pods whose sidecar was injected by v0.1.0 cannot hold calls. The server sends
them `RequireApproval` rules as `Deny` rules until the pods are recreated.

### Approval notifications

The server posts a notification to the webhooks of the rules that hold a call
when it holds the call, and when the approval is approved, denied, expires or
is canceled. Each webhook is configured with Secrets in the policy's
namespace, since URLs of incoming webhooks are credentials:

| Field | Meaning |
|---|---|
| `urlSecretRef` | The Secret key that holds the HTTP or HTTPS URL to post to. |
| `signingKeySecretRef` | Optional. The Secret key that holds the key notifications are signed with. |
| `includeArguments` | Adds the arguments of the held call to notifications. Arguments are omitted by default, since receivers such as chat channels may reach people who may not read approvals. |

```sh
kubectl -n shop create secret generic release-notifications \
  --from-literal=url=https://hooks.example.com/services/T000/B000/XXXX \
  --from-literal=signing-key="$(openssl rand -hex 32)"
```

A notification is a JSON object:

```json
{
  "id": "3f9c2a7b1e0d4c5a.ApprovalRequested",
  "type": "ApprovalRequested",
  "time": "2026-12-26T09:14:05Z",
  "text": "Tool call deploy/rollout of agent release-bot in namespace shop of run 7d2e requires approval 3f9c2a7b1e0d4c5a: Production deployments need the approval of a release manager. It expires at 2026-12-26T10:14:05Z. Decide with kubectl kap approve 3f9c2a7b1e0d4c5a -n shop, or kubectl kap deny 3f9c2a7b1e0d4c5a -n shop.",
  "approval": { "apiVersion": "records.kap.dev/v1beta1", "kind": "Approval", "...": "..." }
}
```

- `type` is `ApprovalRequested`, `ApprovalApproved`, `ApprovalDenied`,
  `ApprovalExpired` or `ApprovalCanceled`, and `approval` is the
  [Approval](api.md#approval) at the time of the event, including the user that the
  run acts for.
- `text` describes the event in the field that chat incoming webhooks display,
  so the URL of a Slack or Mattermost incoming webhook can be used directly.
- The `X-Kap-Webhook-Id` header carries `id`, which is the same for every
  delivery of a notification. Deliveries are retried twice, after 2 and 10
  seconds, on network errors, status 429 and server errors, so receivers may
  get a notification more than once. Notifications of an approval may arrive
  out of order.
- With a signing key, the `X-Kap-Webhook-Timestamp` header carries the Unix
  time of the delivery and `X-Kap-Webhook-Signature` carries `v1=` followed
  by the hex-encoded HMAC-SHA256, with the signing key, of the timestamp, a
  period and the body. Receivers should recompute it and reject old
  timestamps.
- Rules that name the same URL notify it once; arguments are included only if
  all of them include arguments.
- The server does not follow redirects and does not connect to loopback,
  link-local or multicast addresses, such as the instance metadata service of
  cloud providers.
