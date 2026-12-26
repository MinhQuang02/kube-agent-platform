# Policy reference

This page specifies how Kube Agent Platform authorizes the requests of an agent.

## Request kinds

| Operation | Issued when the agent | Target identifier |
|---|---|---|
| `ModelCall` | calls a model through a ModelProvider | `<provider>/<model>` |
| `ToolCall` | calls a tool on a ToolServer | `<server>/<tool>` |
| `Egress` | opens a direct outbound connection | host name |

## Evaluation order

For every request:

1. **Capabilities.** The request must be granted by the Agent spec
   (`spec.models`, `spec.tools`, `spec.egress`). Otherwise it is denied and no
   policy is evaluated.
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
apiVersion: kap.dev/v1alpha1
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
| `run` | `id`, `steps`, `toolCalls`, `tokens`, `cost` (US dollars), `elapsedSeconds` |
| `request` | `operation`, `model.provider`, `model.name`, `tool.server`, `tool.name`, `tool.arguments`, `egress.host`, `egress.port` |

`run` describes the run *before* the request is executed. Fields of request
kinds other than the current one are present with empty values. CEL string,
list and set extensions are available.

Examples:

```cel
// Only allow issues in the OPS project.
request.tool.arguments.project != "OPS"

// Restrict an expensive model to the start of a run.
run.cost > 0.25

// Apply a rule to non-production agents only.
agent.labels["tier"] != "production"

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
```

| Field | Meaning |
|---|---|
| `approval.timeout` | How long the call waits for a decision before it expires and is denied. An approved call must also be executed within this duration after the approval. |
| `approval.reviewers` | Users or groups, as authenticated by the Kubernetes API server, who may decide. Empty allows every user authorized to update `approvals/approval` in the namespace. |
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
