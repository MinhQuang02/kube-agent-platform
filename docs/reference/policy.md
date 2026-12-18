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
   `Deny` action and belongs to a policy in `Enforce` mode. Otherwise it is
   allowed.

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
      action: Deny          # or Audit
      match:
        operations: ["ToolCall"]
        tools: ["*/delete_*"]
      message: Destructive operations require a human operator.
```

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
