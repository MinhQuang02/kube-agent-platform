# Records API reference

The server serves the recorded runs and the audit chains of agents, and
summaries and access graphs of the fleet of agents, as the aggregated API
`records.kap.dev/v1beta1`. The earlier version `v1alpha1` is deprecated; see
[API versions](versions.md). Clients reach it through the Kubernetes API server,
with the same credentials they use for kubectl. Runs are recorded only if the
server is connected to a database; see [Recording runs](#recording-runs).

```sh
kubectl get runs.records.kap.dev -n team-a
kubectl get --raw /apis/records.kap.dev/v1beta1/namespaces/team-a/agents/triage/runs/run-7f3a9c2e1b4d6a80
kubectl get agentsummaries -A
kubectl get agentaccesses -A --field-selector reaches.host=api.github.com
```

## Authentication and authorization

The Kubernetes API server authenticates the user, authorizes the request and
proxies it to the server, which accepts the user's identity only from the API
server's front proxy certificate and checks the authorization again. Access is
configured with ordinary RBAC rules on the resources of the
`records.kap.dev` group:

| Request | Required permission | Granted by |
|---|---|---|
| List the runs of a namespace | `list` on `runs` in the namespace | `view`, `edit`, `admin` |
| List the runs of all namespaces | `list` on `runs`, cluster-wide | a ClusterRoleBinding |
| Read a run by its ID, without steps | `get` on `runs` | `view`, `edit`, `admin` |
| List the runs of an agent, read a run with its steps | `get` on `agents/runs` for the agent | `view`, `edit`, `admin` |
| Score a run | `create` on `runs/scores` in the namespace | `edit`, `admin`, `kap-run-evaluator` |
| List the steps of a namespace | `list` on `steps` in the namespace | `view`, `edit`, `admin` |
| List the steps of all namespaces | `list` on `steps`, cluster-wide | a ClusterRoleBinding |
| List the steps of an agent | `get` on `agents/steps` for the agent | `view`, `edit`, `admin` |
| Export an audit chain | `get` on `agents/audit` for the agent | `edit`, `admin` |
| List or read agent summaries | `list` or `get` on `agentsummaries` | `view`, `edit`, `admin` |
| List or read access graphs | `list` or `get` on `agentaccesses` | `edit`, `admin` |
| List or read approvals | `list` or `get` on `approvals` | `view`, `edit`, `admin`, `kap-approval-reviewer` |
| List or read anomalies | `list` or `get` on `anomalies` | `view`, `edit`, `admin` |
| List activity over time | `list` on `activityintervals` | `view`, `edit`, `admin` |
| Simulate a policy | `create` on `policysimulations` and `list` on `steps` in the namespace | `view`, `edit`, `admin` |
| Approve or deny a held tool call | `update` on `approvals/approval` | `admin`, `kap-approval-reviewer` |

To grant access to the runs of one agent only:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: triage-runs-reader
  namespace: team-a
rules:
  - apiGroups: ["records.kap.dev"]
    resources: ["agents/runs"]
    resourceNames: ["triage"]
    verbs: ["get"]
```

Authorization decisions are cached by the server for ten seconds.

## Resources

### Run

A `Run` is a recorded execution of an agent. Its name is the run ID and it
carries the agent in the `kap.dev/agent` label.

```json
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "Run",
  "metadata": {
    "name": "run-7f3a9c2e1b4d6a80",
    "namespace": "team-a",
    "creationTimestamp": "2026-12-19T10:00:00Z",
    "labels": { "kap.dev/agent": "triage" }
  },
  "agent": "triage",
  "mode": "Service",
  "startedAt": "2026-12-19T10:00:00.120Z",
  "lastStepAt": "2026-12-19T10:00:04.020Z",
  "endedAt": "2026-12-19T10:00:04.020Z",
  "summary": {
    "steps": 4,
    "modelCalls": 2,
    "toolCalls": 1,
    "agentCalls": 0,
    "egressConnections": 0,
    "denials": 1,
    "errors": 0,
    "toolErrors": 0,
    "inputTokens": 1840,
    "outputTokens": 212,
    "costMicros": 6310
  },
  "steps": [
    {
      "id": "4b1e0c9a7d2f6e8a1c3b5d70",
      "time": "2026-12-19T10:00:00.120Z",
      "kind": "ModelCall",
      "runID": "run-7f3a9c2e1b4d6a80",
      "provider": "openai",
      "model": "gpt-4.1-mini",
      "usage": { "inputTokens": 920, "outputTokens": 106, "costMicros": 3155 },
      "decision": { "allowed": true },
      "statusCode": 200,
      "durationMs": 1830
    },
    {
      "kind": "ToolCall",
      "server": "tickets",
      "tool": "close_ticket",
      "decision": {
        "allowed": false,
        "source": "Policy",
        "policy": "ticket-safety",
        "rule": "no-bulk-close",
        "reason": "closing more than 10 tickets requires review"
      },
      "...": "..."
    }
  ]
}
```

`costMicros` is in millionths of a US dollar. `errors` counts the allowed model, tool
and agent calls that failed, because the upstream answered with a server error or not
at all, and `toolErrors` the tool calls whose result reports an error. `endedAt` is set once the run
reported its end. `steps` is included only when the run is read through its
agent; steps have the fields of the sidecar's step events, see the
[sidecar reference](sidecar.md). On clusters that record
[runtime events](runtime-events.md), the steps of task and scheduled runs
also include the process executions, network connections and file accesses
observed in the run's pod, and `summary.runtimeEvents` counts them; `steps`
and the other counts cover governed requests only.

A run that a pod of a revision of the agent executed has a `revision`, taken from the
`kap.dev/revision` label of the pod.

A run that a [call of another agent](../concepts.md#delegation-between-agents)
started has an `origin`, taken from the verified token of the call:

```json
"origin": {
  "parent": { "namespace": "team-a", "agent": "planner", "run": "run-1c0d8e2f4a6b9375" },
  "root": { "namespace": "team-a", "agent": "front-desk", "run": "run-7f3a9c2e1b4d6a80" },
  "depth": 2
}
```

`parent` is the run that made the call, `root` the run at the start of the chain
of calls and `depth` the number of calls in the chain. Readers of the run see
these names even if they cannot read the runs themselves.

A run that [acted for a user](../concepts.md#acting-for-users) has a `user`, taken
from the verified token of the user:

```json
"user": {
  "issuer": "https://login.example.com/realms/corp",
  "subject": "8d1f0c52-6f0e-4c55-9a0e-2f7b1c9d3e64",
  "name": "alice@example.com"
}
```

`name` is present if the IdentityProvider names a claim for it. The groups of the user
are not recorded. Everyone who may read runs sees which users an agent served.

A run that was [evaluated](../concepts.md#evaluation-scores) has `scores`, ordered by
name:

```json
"scores": [
  {
    "name": "helpfulness",
    "value": 0.8,
    "comment": "Answered the question, missed the attachment",
    "scorer": "system:serviceaccount:evals:judge",
    "time": "2026-12-19T10:02:11Z"
  }
]
```

### Step

A `Step` is one recorded step of an agent: a model call, tool call, call to
another agent or egress connection with its policy decision, the end of a run, or a runtime event. Its
name is the step ID, its creation timestamp the time of the step, and it
carries the agent in the `kap.dev/agent` label. `step` holds the fields of
the recorded step, which the [sidecar reference](sidecar.md) and the
[runtime events reference](runtime-events.md) describe.

```json
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "Step",
  "metadata": {
    "name": "01JFW3K8Q4ZP6D2N7Y5T0C9B1A",
    "namespace": "team-a",
    "creationTimestamp": "2026-12-19T10:00:03Z",
    "labels": {"kap.dev/agent": "triage"}
  },
  "step": {
    "id": "01JFW3K8Q4ZP6D2N7Y5T0C9B1A",
    "time": "2026-12-19T10:00:03.324Z",
    "kind": "Egress",
    "namespace": "team-a",
    "agent": "triage",
    "mode": "Service",
    "runID": "run-7f3a9c2e1b4d6a80",
    "pod": "triage-7d9c5-x2kqp",
    "host": "pypi.org",
    "port": 443,
    "decision": {
      "allowed": false,
      "source": "Capability",
      "reason": "egress to host \"pypi.org\" is not granted to the agent"
    },
    "durationMs": 0
  }
}
```

Unlike the steps of a run, which belong to one execution, steps can be listed
across runs, pods and agents: the runtime events of service agents, which
belong to no run, are read this way.

### AuditChain

An `AuditChain` is a page of an agent's audit chain; its name is the agent's
name.

```json
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "AuditChain",
  "metadata": { "name": "triage", "namespace": "team-a" },
  "records": [
    {
      "seq": 1,
      "prevHash": "0000000000000000000000000000000000000000000000000000000000000000",
      "hash": "ea904f7d149395e60960b8ca92574908b7e243ccb0ed51461437e0f07dab5f30",
      "stepTime": "2026-12-19T10:00:00.120Z",
      "data": { "id": "4b1e0c9a7d2f6e8a1c3b5d70", "kind": "ModelCall", "...": "..." }
    }
  ],
  "checkpoints": [
    {
      "namespace": "team-a",
      "agent": "triage",
      "seq": 1,
      "hash": "ea904f7d149395e60960b8ca92574908b7e243ccb0ed51461437e0f07dab5f30",
      "time": "2026-12-19T10:05:00Z",
      "keyID": "3f9a1c0b7e2d4a65",
      "signature": "base64..."
    }
  ],
  "retainedSince": "2026-11-19T00:00:00Z",
  "next": 1001
}
```

### AgentSummary

An `AgentSummary` describes an agent of the fleet: what it is, what it is
granted, its state and its recent activity. Its name, namespace, labels,
generation and creation time are the agent's, so the summaries of a namespace
are the namespace's agents.

```json
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "AgentSummary",
  "metadata": {
    "name": "support-assistant",
    "namespace": "team-support",
    "labels": { "tier": "production" },
    "generation": 4,
    "creationTimestamp": "2026-12-01T09:00:00Z"
  },
  "owner": "team-support",
  "description": "Answers customer questions using the ticket knowledge base.",
  "mode": "Service",
  "workload": "Managed",
  "state": "Active",
  "ready": true,
  "pods": 2,
  "models": ["openai/gpt-5-mini"],
  "tools": ["tickets/search_tickets", "tickets/get_ticket"],
  "slos": ["availability", "latency", "run-cost"],
  "lastActivityTime": "2026-12-19T10:41:07.512Z",
  "last24Hours": {
    "runsEnded": 1840, "steps": 6124, "modelCalls": 4410, "toolCalls": 1714,
    "agentCalls": 0, "egressConnections": 0, "denials": 12,
    "inputTokens": 5210400, "outputTokens": 602310, "costMicros": 3984120
  },
  "last7Days": { "runsEnded": 12015, "...": "..." },
  "last30Days": { "runsEnded": 48210, "...": "..." }
}
```

| Field | Description |
|---|---|
| `workload` | `Managed` when the platform runs the agent's pods from a template, `Attached` when it governs existing pods. |
| `state` | `Active`, `Suspended` or `Quarantined`. A quarantined agent is reported as `Quarantined` even if it is also suspended. |
| `ready`, `pods` | The agent's `Ready` condition and its number of running governed pods. |
| `models`, `tools` | Granted models as `provider/model` and tools as `server/tool`. The second part is a glob pattern; `*` grants all models of the provider or all tools of the server. |
| `agents` | Agents the agent may call, as `namespace/name`. |
| `hosts`, `slos` | Hosts the agent may connect to directly, and the names of its SLOs. |
| `lastActivityTime` | Time of the agent's most recent recorded step within the retention period. |
| `last24Hours`, `last7Days`, `last30Days` | Totals of the agent's recorded steps over the last 24, 168 and 720 hours, in whole hours including the current one and within the retention period. `runsEnded` counts the runs that reported their end, `denials` the requests that were denied, and `costMicros` the cost of model calls in millionths of a US dollar. Absent when recording is not configured. |

### AgentAccess

An `AgentAccess` is the access graph of an agent: what it may reach, according
to its declaration and the cluster's RBAC rules, and what it was observed to
use during the observation period. Its name, namespace, labels and creation
time are the agent's.

```json
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "AgentAccess",
  "metadata": { "name": "triage", "namespace": "team-a" },
  "observedSince": "2026-12-05T00:00:00Z",
  "models": [
    { "grant": "openai/gpt-5*", "endpoint": "https://api.openai.com/v1", "allowed": 4210, "lastAllowed": "2026-12-19T10:41:07Z" }
  ],
  "tools": [
    { "grant": "tickets/*", "endpoint": "http://tickets.team-a.svc/mcp", "allowed": 1714, "lastAllowed": "2026-12-19T10:40:51Z" }
  ],
  "hosts": [{ "grant": "api.github.com", "allowed": 0 }],
  "credentials": [{ "secret": "openai-key", "key": "apiKey", "via": "ModelProvider/openai" }],
  "serviceAccounts": ["kap-agent-triage"],
  "secrets": [
    { "namespace": "team-a", "name": "triage-db", "verbs": ["mount"], "via": "env DB_PASSWORD of container agent of the pod template" },
    { "namespace": "team-a", "name": "*", "verbs": ["get", "list"], "via": "RoleBinding/team-a/triage-secrets → Role/secret-reader" }
  ],
  "permissions": [
    { "namespace": "team-a", "apiGroups": [""], "resources": ["secrets"], "verbs": ["get", "list"],
      "via": "RoleBinding/team-a/triage-secrets → Role/secret-reader" }
  ],
  "observed": [
    { "kind": "Model", "target": "openai/gpt-5-mini", "grant": "openai/gpt-5*", "allowed": 4210, "denied": 0 },
    { "kind": "Host", "target": "pastebin.com", "allowed": 0, "denied": 3, "lastDenied": "2026-12-18T22:03:11Z" }
  ],
  "findings": [
    { "type": "BroadGrant", "kind": "Tool", "target": "tickets/*", "message": "all tools of ToolServer tickets are granted" },
    { "type": "BroadGrant", "kind": "Secret", "target": "team-a/*",
      "message": "all secrets of namespace team-a can be read through RoleBinding/team-a/triage-secrets → Role/secret-reader" },
    { "type": "DeniedAccess", "kind": "Host", "target": "pastebin.com", "message": "3 requests denied without a grant" },
    { "type": "UnusedGrant", "kind": "Host", "target": "api.github.com", "message": "not used since 2026-12-05" }
  ]
}
```

| Field | Description |
|---|---|
| `models`, `tools`, `agents`, `hosts` | The agent's grants, with the allowed requests they covered during the observation period and the endpoint of the provider, tool server or agent. A grant of an agent that does not admit the caller has no endpoint. |
| `credentials` | Secret keys that the platform uses on the agent's behalf to call its model providers and tool servers. The agent cannot read them, but it can use them through the platform. |
| `serviceAccounts` | Service accounts of the pod template of a managed agent and of the agent's running pods. |
| `secrets` | Secrets the agent's pods can read: mounted into its containers as volumes or environment variables (verb `mount`), or readable through the Kubernetes API with the RBAC permissions of their service accounts. `*` stands for all secrets of a namespace or all namespaces. The platform's injected containers are not included. |
| `permissions` | RBAC rules that apply to the service accounts, through bindings of the account or of the `system:serviceaccounts`, `system:serviceaccounts:<namespace>` and `system:authenticated` groups. Rules of role bindings apply in the binding's namespace; rules without a namespace apply cluster-wide. Bindings labeled `kubernetes.io/bootstrapping`, which Kubernetes creates for every cluster, are excluded. |
| `observedSince` | Start of the observation period: the beginning of the UTC day 14 days ago by default (`--access-observation-period`). Absent when recording is not configured. |
| `observed` | Every model (`provider/model`), tool (`server/tool`), agent (`namespace/name`) and host the agent requested during the observation period, with the grant that covers it. `denied` counts the requests denied by capabilities or policies; denials by run limits, budgets or the agent's state are not access decisions and are not counted. |
| `findings` | `UnusedGrant`: a grant that covered no allowed request during the observation period, reported only for agents created before it started. `DeniedAccess`: denied requests for a target, without a covering grant or denied by a policy despite one. `BroadGrant`: a grant of all models of a provider, all tools of a server, or all secrets of a namespace or the cluster. |

Grants are an upper bound: guardrail policies may deny requests that grants
allow. RBAC permissions apply only when the pods mount a service account token.

### Approval

A tool call held by a `RequireApproval` rule. Its name is the approval ID.

```yaml
apiVersion: records.kap.dev/v1beta1
kind: Approval
metadata:
  name: 3f9c2a7b1e0d4c5a
  namespace: shop
  labels:
    kap.dev/agent: support-assistant
  creationTimestamp: "2026-12-26T09:14:02Z"
spec:
  agent: support-assistant
  run: 7c1e9a0b52d34f61a8e0c3b2
  pod: support-assistant-6d9f7-x2k4p
  toolServer: payments
  tool: refund
  arguments: {"order": "A-1042", "amount": 250}
  rules:
    - policy: finance-guardrails
      rule: large-refunds
      message: Refunds over $100 need the approval of the finance team.
      reviewers:
        - kind: Group
          name: finance
  timeout: 30m0s
status:
  state: Approved          # Pending, Approved, Denied, Expired or Canceled
  expiresAt: "2026-12-26T09:46:40Z"
  reviewer: alice@example.com
  reason: Verified with the customer.
  decidedAt: "2026-12-26T09:16:40Z"
  usedAt: "2026-12-26T09:16:41Z"
```

| Field | Description |
|---|---|
| `spec.user` | The `issuer`, `subject` and `name` of the user that the [run](#run) acts for, if it has one. |
| `spec.arguments` | The tool call's arguments, recorded regardless of the agent's payload capture mode. Arguments larger than 64 KiB are omitted and `spec.argumentsOmitted` is `true`. |
| `spec.rules` | The `RequireApproval` rules that matched, with their messages and reviewer restrictions. |
| `spec.timeout` | The shortest timeout of the rules. |
| `status.expiresAt` | When a pending approval expires, or when an approved call can no longer be executed. |
| `status.usedAt` | When the approved call was executed. An approval is used at most once. |

Approvals are removed with the recorded runs after the retention period.

### Anomaly

Behavior of an agent that deviates from its own recent history; see
[Anomalies](../concepts.md#anomalies). The creation timestamp is when it
occurred.

```yaml
apiVersion: records.kap.dev/v1beta1
kind: Anomaly
metadata:
  name: 5d0f1c7e9ab24a63b8e01f42
  namespace: shop
  creationTimestamp: "2026-12-26T09:12:31Z"
  labels:
    kap.dev/agent: support-assistant
agent: support-assistant
run: 7d2e41
type: RunOutlier
message: "Tool calls: 60, 6.7 times the 95th percentile of the agent's last 214 runs (9)"
metric:
  name: toolCalls
  value: 60
  threshold: 27
  percentile95: 9
  runs: 214
```

| Field | Description |
|---|---|
| `type` | `NewAccess` or `RunOutlier`. |
| `run` | The run in which the anomaly occurred. |
| `access` | For `NewAccess`: `kind`, which is `Model`, `Tool`, `Agent`, `Host`, `Program` or `File`, and `target`, such as `openai/gpt-5-mini`, `payments/refund`, `api.github.com` or `/usr/bin/curl`. |
| `metric.name` | For `RunOutlier`: `costMicros`, `tokens`, `modelCalls`, `toolCalls`, `agentCalls`, `egressConnections`, `denials` or `durationMs`. |
| `metric.value`, `metric.threshold` | The run's total, and the lowest value that is reported. |
| `metric.percentile95`, `metric.runs` | The 95th percentile of the runs compared with, and their number. |

Anomalies are removed after the retention period.

### ActivityInterval

An `ActivityInterval` totals the recorded steps of a namespace, or of one of its agents, in
an hour or a day. Its name and its creation timestamp are the start of the interval.

```json
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "ActivityInterval",
  "metadata": { "name": "20261218t230000z", "namespace": "team-a", "labels": { "kap.dev/agent": "triage" } },
  "agent": "triage",
  "start": "2026-12-19T00:00:00+01:00",
  "end": "2026-12-20T00:00:00+01:00",
  "activity": {
    "runsEnded": 1840, "steps": 6124, "modelCalls": 4410, "toolCalls": 1714,
    "agentCalls": 0, "egressConnections": 0, "denials": 12,
    "inputTokens": 5210400, "outputTokens": 602310, "costMicros": 3984120
  }
}
```

`agent` and the label are present if the list was restricted to an agent. `activity` has the
fields of the totals of an [AgentSummary](#agentsummary). Intervals without activity are not
listed.

## Endpoints

Paths are relative to `/apis/records.kap.dev/v1beta1`.

### List runs

```text
GET /namespaces/{namespace}/runs
GET /runs
GET /namespaces/{namespace}/agents/{agent}/runs
```

Returns a `RunList` of runs without their steps, most recently started first,
or a Table when the `Accept` header asks for one, as `kubectl get` does.

| Query parameter | Description |
|---|---|
| `labelSelector` | `kap.dev/agent=<agent>` selects the runs of one agent; no other selector is supported. |
| `fieldSelector` | Selects runs that calls of other agents started: any of `origin.root.namespace`, `origin.root.agent` and `origin.root.run` for the chains that start at a run, and `origin.parent.namespace`, `origin.parent.agent` and `origin.parent.run` for the runs started directly by a run; `user` for the runs that acted for the user with this subject or name, and `user.subject` and `user.issuer` to match them exactly; `revision` for the runs of a revision of the agent. Selectors use `=` or `==`. |
| `since` | Excludes runs that started earlier: an RFC 3339 time or a duration such as `1h`. |
| `limit` | Maximum number of runs, capped at 1000. Defaults to 1000. |
| `continue` | Continues a list from the `metadata.continue` value of the previous page. |

```sh
kubectl get runs.records.kap.dev -n team-a -l kap.dev/agent=triage
```

```text
NAME                  AGENT    STATUS   STEPS   DENIALS   TOKENS   COST      DURATION   AGE
run-7f3a9c2e1b4d6a80  triage   Ended    4       1         2052     $0.00631  3s         5m
```

### Read a run

```text
GET /namespaces/{namespace}/agents/{agent}/runs/{run}
GET /namespaces/{namespace}/runs/{run}
```

Returns a `Run`. Through its agent, the run includes its steps in the order
they happened; the `limit` query parameter caps their number (1 to 1000,
default 1000). By run ID alone, as `kubectl get runs.records.kap.dev <run ID>`
requests it, the run has no steps.

### Score a run

```text
POST /namespaces/{namespace}/runs/{run}/scores
```

Records a score of a run. The body is a `RunScore`:

| Field | Description |
|---|---|
| `name` | What the score measures: a DNS label, such as `helpfulness`. A score with the name of an existing one replaces it. A run has at most 32 scores. |
| `value` | From 0, the worst, to 1, the best. |
| `comment` | An optional explanation of up to 1024 bytes. |

```sh
kubectl create --raw /apis/records.kap.dev/v1beta1/namespaces/team-a/runs/run-7f3a9c2e1b4d6a80/scores -f - <<'JSON'
{"apiVersion": "records.kap.dev/v1beta1", "kind": "RunScore",
 "name": "helpfulness", "value": 0.8, "comment": "Answered the question"}
JSON
```

The response is `201 Created` with the recorded score, in which the server sets
`scorer` to the authenticated user and `time`. The service accounts of an agent's pods
cannot score the runs of the agent.

### List steps

```text
GET /namespaces/{namespace}/steps
GET /steps
GET /namespaces/{namespace}/agents/{agent}/steps
```

Returns a `StepList`, most recent first, or a Table when the `Accept` header
asks for one.

| Query parameter | Description |
|---|---|
| `labelSelector` | `kap.dev/agent=<agent>` selects the steps of one agent; no other selector is supported. |
| `fieldSelector` | Any of `step.kind`, `step.runID`, `step.pod`, `step.decision.allowed` and `metadata.namespace`, with `=` or `==`. |
| `since` | Excludes earlier steps: an RFC 3339 time or a duration such as `1h`. |
| `limit` | Maximum number of steps, capped at 1000. Defaults to 1000. |
| `continue` | Continues a list from the `metadata.continue` value of the previous page. |

```sh
kubectl get steps.records.kap.dev -n team-a --field-selector step.decision.allowed=false
```

```text
NAME                         AGENT    KIND       TARGET                 DECISION                                     RUN                    AGE
01JFW3K8Q4ZP6D2N7Y5T0C9B1A   triage   Egress     pypi.org:443           denied (Capability)                          run-7f3a9c2e1b4d6a80   5m
01JFW3H2B7RM1X0F4E8V6S3D9K   triage   ToolCall   tickets/close_ticket   denied (Policy ticket-safety/no-bulk-close)  run-1c0d8e2f4a6b9375   9m
```

`-o wide` adds the pod of each step.

### Export an audit chain

<a id="audit-export"></a>

```text
GET /namespaces/{namespace}/agents/{agent}/audit
```

Returns an `AuditChain`: the chain records in sequence order, each with the
recorded step it attests, and, on the first page, the signed checkpoints of the
chain.

| Query parameter | Description |
|---|---|
| `from` | First sequence number to return. Defaults to the start of the chain. |
| `limit` | Maximum number of records, 1 to 1000. Defaults to 1000. |

`next` is the `from` value of the next page and is omitted on the last page.
A record has no `data` when its step was removed by the retention policy;
`retainedSince` is the time before which that is expected.

To verify an export:

1. For every record, compute `SHA-256("kap-audit-record/v1" || prevHash ||
   seq as a big-endian 64-bit integer || canonical(data))`, where canonical is
   the JSON encoding of `data` with object keys sorted, no insignificant
   whitespace and no HTML escaping, and compare it to `hash`.
2. Check that sequence numbers are contiguous and that each `prevHash` equals
   the `hash` of the previous record. The first record of a chain has
   sequence number 1 and a `prevHash` of zeros.
3. For every checkpoint, look up the public key `<keyID>.pem` in the
   `kap-audit-public-keys` ConfigMap of the platform namespace and verify the
   Ed25519 signature over the newline-separated fields
   `kap-audit-checkpoint/v1`, namespace, agent, seq, hash, time
   (RFC 3339 with nanoseconds) and keyID; then check that `hash` equals the
   hash of the record with the same sequence number.
4. Check that the latest checkpoint attests the last record, or that the
   records after it are recent enough to be covered by the next checkpoint.

### List and read agent summaries

```text
GET /namespaces/{namespace}/agentsummaries
GET /agentsummaries
GET /namespaces/{namespace}/agentsummaries/{agent}
```

Returns an `AgentSummaryList` ordered by namespace and name, or one
`AgentSummary`. kubectl lists them as a table with the owner, mode, state,
pods, and the runs, denials and cost of the last 24 hours:

```text
$ kubectl get agentsummaries -n team-support
NAME                OWNER          MODE      STATE    PODS   RUNS/24H   DENIALS/24H   COST/24H   LAST ACTIVITY   AGE
support-assistant   team-support   Service   Active   2      1840       12            $3.98412   4s              18d
```

| Query parameter | Description |
|---|---|
| `labelSelector` | Selects agents by their labels, with the full label selector syntax. |
| `fieldSelector` | `metadata.name` and `metadata.namespace`; no other field is supported. |
| `limit` | Maximum number of summaries, capped at 500. Defaults to 500. |
| `continue` | Continues a list from the `metadata.continue` value of the previous page. |

Summaries are served without recording, with their activity fields absent.
The activity in a list may be ten seconds old; the summary of a single agent is current.

For agents with [revisions](../concepts.md#revisions-and-rollouts), `rollout` is the
phase of the rollout of the latest one, such as `AwaitingPromotion`.

### List and read access graphs

```text
GET /namespaces/{namespace}/agentaccesses
GET /agentaccesses
GET /namespaces/{namespace}/agentaccesses/{agent}
```

Returns an `AgentAccessList` ordered by namespace and name, or one
`AgentAccess`. kubectl lists them as a table with the number of grants,
credentials and secret access paths, and the number of broad grants, unused
grants and denied targets:

```text
$ kubectl get agentaccesses -n team-a
NAME      MODELS   TOOLS   HOSTS   CREDENTIALS   SECRETS   BROAD   UNUSED   DENIED   AGE
triage    1        1       1       1             2         2       1        1        30d
```

Field selectors answer which agents can reach or used a target. `reaches.*`
evaluates the agents' grants with the same pattern semantics as the sidecar;
`uses.*` evaluates the allowed requests of the observation period:

| Field | Selects agents that |
|---|---|
| `reaches.model=<provider>/<model>` | are granted the model |
| `reaches.tool=<server>/<tool>` | are granted the tool |
| `reaches.agent=<namespace>/<agent>` | are granted calls to the agent |
| `reaches.host=<host>` | may connect to the host directly |
| `reaches.modelProvider=<name>`, `reaches.toolServer=<name>` | are granted any model of the provider or tool of the server |
| `reaches.secret=[<namespace>/]<name>` | can read the secret, or use it as a credential; the namespace defaults to the agent's |
| `uses.model=<provider>/<model>`, `uses.tool=<server>/<tool>`, `uses.agent=<namespace>/<agent>`, `uses.host=<host>` | made allowed requests to the target |
| `metadata.name`, `metadata.namespace` | have the name or namespace |

Requirements are combined with commas and support `=`, `==` and `!=`:

```sh
kubectl get agentaccesses -A --field-selector reaches.secret=payments/stripe-key
kubectl get agentaccesses -A --field-selector reaches.tool=github/delete_repository,uses.tool!=github/delete_repository
```

`labelSelector`, `limit` and `continue` work as for agent summaries; pages
count the access graphs that match the field selector.

### List, read and decide approvals

```text
GET /namespaces/{namespace}/approvals
GET /approvals
GET /namespaces/{namespace}/approvals/{name}
PUT /namespaces/{namespace}/approvals/{name}/approval
```

Lists return an `ApprovalList`, most recently requested first. kubectl lists
approvals as a table:

```text
$ kubectl get approvals.records.kap.dev -n shop
NAME               AGENT               TOOL             STATE      REVIEWER            EXPIRES   AGE
3f9c2a7b1e0d4c5a   support-assistant   payments/refund  Pending    -                   27m       3m
91be04d27a6f3c18   support-assistant   payments/refund  Approved   alice@example.com   -         2h
```

| Query parameter | Description |
|---|---|
| `labelSelector` | `kap.dev/agent=<agent>` selects the approvals of one agent. |
| `fieldSelector` | `status.state=<state>` selects approvals in one state. |
| `limit`, `continue` | Page through the list, as for runs. |

A reviewer decides a pending approval with a `PUT` to its `approval`
subresource, whose body is the approval with `status.state` set to `Approved`
or `Denied` and an optional `status.reason` of up to 1024 bytes; other fields
are ignored. The response is the decided approval:

```sh
kubectl replace --raw /apis/records.kap.dev/v1beta1/namespaces/shop/approvals/3f9c2a7b1e0d4c5a/approval -f - <<'JSON'
{"apiVersion": "records.kap.dev/v1beta1", "kind": "Approval",
 "status": {"state": "Approved", "reason": "Verified with the customer."}}
JSON
```

The reviewer must also be listed by every matching rule that lists reviewers,
and may not be the service account of the agent's pod. An approval that is no
longer pending cannot be decided; the response is `409 Conflict`.

### List and read anomalies

```text
GET /namespaces/{namespace}/anomalies
GET /anomalies
GET /namespaces/{namespace}/anomalies/{name}
```

Lists return an `AnomalyList`, most recent first, which kubectl prints as a
table.

| Query parameter | Description |
|---|---|
| `labelSelector` | `kap.dev/agent=<agent>` selects the anomalies of one agent. |
| `fieldSelector` | `type=<type>` and `run=<run>`, separated by a comma. |
| `since` | An RFC 3339 time or a duration such as `24h`. |
| `limit`, `continue` | Page through the list, as for runs. |

### List activity over time

```text
GET /namespaces/{namespace}/activityintervals
GET /activityintervals
```

Returns an `ActivityIntervalList`, the earliest interval first. Lists that cover more than one agent may be ten seconds old. A list of all namespaces has
an item for each namespace and interval.

| Query parameter | Description |
|---|---|
| `interval` | `Hour`, the default, or `Day`. |
| `since` | An RFC 3339 time or a duration such as `168h`; `24h` by default. Only intervals that start later are listed, so that none is incomplete except the current one. Hours can be listed for 31 days and days for 366, within the retention period. |
| `timeZone` | The time zone in which days start, as a name of the IANA database such as `Europe/Berlin`; `UTC` by default. Steps are totaled per hour of UTC, so in time zones with an offset of half an hour, the hour around midnight belongs to the day in which it starts. |
| `labelSelector` | `kap.dev/agent=<agent>` selects the activity of one agent. |

```sh
kubectl get activityintervals -n team-a
kubectl get --raw '/apis/records.kap.dev/v1beta1/activityintervals?interval=Day&since=720h&timeZone=Europe/Berlin'
```

### Simulate a policy

```text
POST /namespaces/{namespace}/policysimulations
```

Evaluates an AgentPolicy against the recorded requests of the agents that it selects, and
returns those whose outcome it would have changed. [Testing a
policy](policy.md#testing-a-policy) describes what is compared. Nothing is stored or changed.

| Field of `spec` | Description |
|---|---|
| `policy` | The `spec` of the AgentPolicy. Fields that do not exist are rejected. |
| `policyName` | The name of the AgentPolicy in the namespace that the policy replaces. Without a name, it is evaluated in addition to all policies. |
| `agent` | Evaluates only the requests of this agent. |
| `period` | How far to go back, `24h` by default. |

```sh
kubectl create --raw /apis/records.kap.dev/v1beta1/namespaces/shop/policysimulations -f - <<EOF
{
  "apiVersion": "records.kap.dev/v1beta1",
  "kind": "PolicySimulation",
  "spec": {
    "policyName": "refund-limits",
    "policy": {
      "rules": [{"name": "large-refunds", "action": "Deny", "match": {"tools": ["shop/refund"]},
                 "when": "request.tool.arguments.amount > 100"}]
    },
    "period": "168h"
  }
}
EOF
```

The response is the object with a `status`:

| Field of `status` | Description |
|---|---|
| `from`, `to` | The period that was evaluated. |
| `truncated` | Set if the period has more than 100,000 requests. Only the latest are evaluated, and `from` is the time of the earliest of them. |
| `evaluated` | Requests that the policy was evaluated for. Requests that the agent's grants do not cover are not among them. |
| `denied`, `held` | Requests that would have been denied or held for approval, and were not. |
| `allowed` | Requests that were denied or held, and would have been allowed. |
| `undetermined` | Requests whose outcome depends on a value that was not recorded. |
| `rules` | For each rule, the requests that it `matched`, those of them for which its condition `failed`, and those for which it is `undetermined`, whether or not the outcome changes. |
| `agents` | The counts of each selected agent. |
| `examples` | The ten latest requests of each outcome, with the rule that decides it. |

A server runs one simulation at a time and answers others with `429` if they wait too long.
A simulation that takes longer than 45 seconds fails with `504`; select a shorter period or
one agent.

### Errors

Errors are returned as Kubernetes `Status` objects:

| Code | Reason | Meaning |
|---|---|---|
| `400` | `BadRequest` | Invalid namespace, agent name or query parameter. |
| `401` | `Unauthorized` | The request did not come through the Kubernetes API server. |
| `403` | `Forbidden` | The user lacks the required permission, or may not decide the approval. |
| `404` | `NotFound` | The run, approval or anomaly is not recorded, or the agent does not exist. |
| `405` | `MethodNotAllowed` | The method is not supported: the API serves reads, scores, approval decisions and policy simulations, and no watches. |
| `409` | `Conflict` | The approval is no longer pending. |
| `410` | `Expired` | The `continue` token is invalid; restart the list. |
| `422` | `Invalid` | The decision's state is not `Approved` or `Denied`, or its reason is too long. The score or the simulated policy is invalid. |
| `429` | `TooManyRequests` | The server is busy with another policy simulation. |
| `503` | `ServiceUnavailable` | Recording is not configured, or the database or the Kubernetes API is unavailable. |
| `504` | `Timeout` | The policy simulation took too long. |

## Recording runs

The server records runs and steps in PostgreSQL 14 or later when the
`kap-database` Secret in the platform namespace holds a connection string in
its `url` key:

```sh
kubectl -n kap-system create secret generic kap-database \
  --from-literal=url='postgres://kap:PASSWORD@postgres.example.com:5432/kap?sslmode=verify-full'
kubectl -n kap-system rollout restart deployment/kap-server
```

The server creates its tables on startup and migrates them on upgrades. Steps
are stored in daily partitions, the activity of every agent is totaled per
hour, and its use of models, tools, agents and hosts per day, as steps are recorded.
Partitions, runs, activity and access totals and audit records older than the
retention period, 30 days by default (`--retention`), are
deleted hourly.
Audit checkpoints are signed every five minutes (`--audit-checkpoint-interval`).

For development and evaluation, `config/postgres` deploys a single PostgreSQL
instance without persistent storage and creates the Secret:

```sh
kubectl apply -k config/postgres
kubectl -n kap-system rollout restart deployment/kap-server
```

Recording is idempotent: a step that a sidecar delivers more than once is
recorded once. While the database is unavailable, the server rejects event
batches and sidecars keep them buffered and retry.
