# Concepts

This page introduces the resources and ideas that Kube Agent Platform (KAP) is
built on. All resources belong to the `kap.dev/v1beta1` API group and are
namespaced. [API versions](reference/versions.md) describes what to rely on.

## Agents

An **Agent** declares an AI agent workload and the conditions under which it is
governed: which models, tools and hosts it may reach, how much a single run may
consume, and what is recorded about it.

### Workload modes

The `spec.mode` field describes how the agent runs and how its executions are
delimited into runs:

| Mode | Workload managed by KAP | What a run is |
|---|---|---|
| `Service` | Deployment | The handling of one inbound request |
| `Task` | One Job per `AgentTask`, or a sandbox of a [warm pool](#warm-pools) | One task, executed in its own pod |
| `Scheduled` | CronJob | One scheduled execution |

### Managed and attached agents

An agent's pods come from exactly one of two sources:

- **Managed** (`spec.workload.template`): KAP creates the Deployment, Job or
  CronJob from the pod template. Each managed agent gets a dedicated
  ServiceAccount (`kap-agent-<name>`) unless the template names one.
- **Attached** (`spec.workload.selector`): KAP governs existing pods in the same
  namespace that match the label selector, for example pods deployed by a Helm
  chart, or by [kagent](../examples/README.md#kagent-governing-the-agents-of-another-platform).
  KAP does not change how those pods are deployed.

### Operational states

- `spec.suspend: true` stops the agent. Managed Deployments are scaled to zero,
  schedules are paused, and new tasks stay pending.
- `spec.quarantine` blocks all network traffic of the agent's pods with a
  deny-all NetworkPolicy while keeping the pods running for investigation.

The `Suspended` and `Quarantined` conditions report these states, and `status.pods`
reports the number of running governed pods. The `Ready` condition is `True` when the
objects that the agent refers to exist, its resources are applied and, for managed
service agents, its Deployment is available.

### Scaling

`spec.replicas` is the number of pods of a managed Service agent. Agents have the `scale`
subresource, so the usual tools change it:

```sh
kubectl scale agents.kap.dev/triage --replicas=5 -n team-a
```

A HorizontalPodAutoscaler can do so by load. Agents mostly wait for models and tools, so
their CPU usage says little. With a limit on the [runs per pod](#runs-per-pod), the share of
the capacity in use does:

```yaml
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: triage
  namespace: team-a
spec:
  scaleTargetRef:
    apiVersion: kap.dev/v1beta1
    kind: Agent
    name: triage
  minReplicas: 2
  maxReplicas: 20
  metrics:
    - type: Pods
      pods:
        metric:
          name: kap_sidecar_runs_in_progress
        target:
          type: AverageValue
          averageValue: 700m     # of maxRunsPerPod: 1
```

The [metric](reference/metrics.md#sidecar-metrics) reaches the autoscaler through an adapter
for the custom metrics API, such as the Prometheus Adapter. Set `spec.replicas` when you
create the agent, since the autoscaler starts from it, and let your GitOps tool ignore later
changes of the field. Attached agents are scaled through their own workload.

Scaling down and rollouts remove pods while clients send requests. For a moment after a
pod begins to terminate, the cluster still routes new requests to it, which fail if the
agent stops at once. Let its container wait before it stops:

```yaml
lifecycle:
  preStop:
    sleep: {seconds: 5}
```

Requests in progress then have the rest of `terminationGracePeriodSeconds` to finish. The
sidecar keeps serving the agent until its container has stopped.

### Revisions and rollouts

By default, a change to an agent applies to all of its pods at once. With
`spec.rollout`, a managed `Service` or `Task` agent has **revisions**, and a new one
can take over the agent's work in steps:

```yaml
apiVersion: kap.dev/v1beta1
kind: Agent
metadata:
  name: support
spec:
  replicas: 4
  rollout:
    steps:
      - weight: 25
        minDuration: 30m
      - weight: 50
        minDuration: 2h
    promotion: Manual
  # ...
```

An **AgentRevision** is an immutable snapshot of the settings that determine what the
agent does: its pod template, runtime, models, tools, callable agents, egress and
limits. Changing any of them creates the next revision, such as `support-7`. Other
settings, such as `replicas`, `owner` or `slos`, do not. The pods of a `Service` agent are
replaced once when `spec.rollout` is added or removed, because they carry the label
`kap.dev/revision`.

A new revision starts as the **candidate**, next to the **stable** revision:

- A `Service` agent runs the candidate in a second Deployment, `kap-candidate-<name>`.
  `weight` is the percentage of the agent's pods, rounded up to whole pods, and the
  stable revision gives up pods as the candidate's become available. The pods have the
  same labels, so that Services send requests to both.
- For a `Task` agent, `weight` is the percentage of new AgentTasks that the candidate
  executes. `status.revision` of an AgentTask names its revision.

A step ends when the candidate's pods are available, `minDuration` has passed and the
[gates](#gates) pass. After the last one, the candidate becomes the stable revision, or
waits for an operator if `promotion` is `Manual`. Without `steps`, a new revision replaces
the stable one at once, and the agent only keeps its history.

Pods are governed by the grants and limits of the revision that they run: a new tool is
available to the candidate, but not to the stable revision. There are three exceptions,
which take effect without steps:

- A revision that only removes grants applies to all pods at once.
- Returning to the settings of a revision that was stable before is a rollback.
- AgentPolicies, budgets, `suspend`, `quarantine` and stopped runs are not part of
  revisions. Use a `Deny` rule to withdraw access immediately while other changes are
  rolled out.

A candidate that fails a gate, or whose pods do not become available within the
Deployment's progress deadline, is **rejected**: its pods are removed, and the agent keeps
running the stable revision. The platform does not try it again until the settings change
or an operator asks for it.

The agent's status names the `stableRevision` and the `candidateRevision`, and describes
the `rollout`. The `RolledOut` condition is `True` when the agent runs the revision of its
spec. Operators decide about a revision with an annotation that names it:

| Annotation on the Agent | Effect |
|---|---|
| `rollout.kap.dev/promote=<revision>` | Makes the revision of the agent's spec the stable one without waiting for the remaining steps |
| `rollout.kap.dev/reject=<revision>` | Rejects the candidate |
| `rollout.kap.dev/retry=<revision>` | Rolls out the settings of the rejected revision again, as a new revision |

The [kubectl plugin](reference/kubectl-plugin.md#rollouts) and the web console set these
annotations:

```sh
kubectl kap rollout status support -n team-support
kubectl kap rollout promote support -n team-support
```

Each run records the revision that executed it. The agent keeps `historyLimit` (default
10) earlier revisions. See [ADR 0023](adr/0023-agent-revisions.md).

#### Gates

Gates decide by the candidate's runs whether a rollout continues:

```yaml
spec:
  rollout:
    steps:
      - weight: 10
        minRuns: 50
      - weight: 50
        minRuns: 200
    gates:
      - name: errors
        measure: ErrorRate
        threshold: "5"
        maxRegression: "2"
      - name: cost
        measure: CostPerRun
        maxRegression: "20"
      - name: answers
        measure: Score
        score: groundedness
        threshold: "0.8"
        minRuns: 20
```

A step ends when `minRuns` runs of the candidate have ended during the step and all gates
pass. As soon as a gate fails, the candidate is rejected, also in a later step or while it
waits for promotion.

| `measure` | Value | Unit of `threshold` | Unit of `maxRegression` |
|---|---|---|---|
| `ErrorRate` | Model, tool and agent calls that failed | Percent | Percentage points |
| `ToolErrorRate` | Tool calls whose result reports an error | Percent | Percentage points |
| `DenialRate` | Governed requests that were denied | Percent | Percentage points |
| `CostPerRun` | Mean model cost of a run | US dollars | Percent |
| `TokensPerRun` | Mean input and output tokens of a run | Tokens | Percent |
| `StepsPerRun` | Mean number of governed requests of a run | Requests | Percent |
| `DurationPerRun` | Mean duration of a run | Seconds | Percent |
| `Score` | Mean of the [evaluation score](#evaluation-scores) named by `score` | 0 to 1 | Percent |

`threshold` is the worst value that passes: the highest one, or the lowest one for scores.
`maxRegression` is how much worse than the stable revision the candidate may be. If both
are set, the stricter one applies.

Gates consider the runs of the candidate that ended since its rollout started. The stable
revision is always measured too, by its runs since one day before. A gate is undecided until the
candidate, and for `maxRegression` also the stable revision, has the `minRuns` of the gate,
which defaults to that of the first step. The rollout waits for undecided gates; an
operator can promote the candidate without them.

The status of the candidate's AgentRevision shows the measured values:

```sh
kubectl kap rollout status support -n team-support
```

Gates and `minRuns` require that the server records runs in a database. See
[ADR 0024](adr/0024-rollout-gates.md), and the
[`rollout` example](../examples/README.md#rollout-a-changed-prompt-that-has-to-prove-itself)
for an agent whose runs are scored by a scheduled job.

### Fleet inventory

Every agent has an **agent summary** in the `records.kap.dev` API that
combines its declaration, its state and its recorded activity over the last 24
hours, 7 days and 30 days: runs, steps, denials, tokens and cost. Summaries list the
whole fleet, or the agents of a namespace or label selector:

```sh
kubectl get agentsummaries -A
kubectl get agentsummaries -n team-support -l tier=production -o yaml
```

**Activity over time** divides the same totals into hours or days, for each namespace or for
one agent. It shows when an agent became more expensive, or which team causes the cost of
a cluster:

```sh
kubectl kap activity -A --since 720h
kubectl kap activity -n team-support --agent support-assistant
```

See the API reference of [agent summaries](reference/api.md#agentsummary) and
[activity intervals](reference/api.md#activityinterval).

### Access graphs and blast radius

Every agent also has an **access graph**: the models, tools, agents, hosts and
credentials it is granted, the secrets its pods can read and the RBAC
permissions of their service accounts, compared with the targets it was
observed to request. Findings point out unused grants, denied requests and
grants of whole scopes. Field selectors answer the reverse question, which
agents can reach a target:

```sh
kubectl get agentaccess triage -n team-a -o yaml
kubectl get agentaccesses -A --field-selector reaches.host=api.github.com
```

See the [API reference](reference/api.md#agentaccess).

### Anomalies

The platform compares every agent with its own recent history, 14 days by
default, and records an **anomaly** when its behavior deviates. No thresholds
need to be declared per agent. There are two types:

- **NewAccess**: the agent used a model, tool, agent or host that it did not use
  within the history, although its grants allow it. With
  [runtime events](#runtime-events), the first execution of a program and the
  first access to a watched file are reported as well. New access is reported
  once the agent has been active for a learning period of three days, and not
  for kinds of targets of which the agent uses a hundred or more, such as the
  hosts of a browsing agent.
- **RunOutlier**: a run ended with a cost, token count, number of model calls,
  tool calls, agent calls, egress connections or denials, or a duration, of at least three
  times the 95th percentile of the agent's last 500 runs. The agent needs 20
  recent runs, and small totals are never reported.

An unusual tool or a run that suddenly makes ten times as many calls can be the
first sign of a prompt injection, a faulty deployment or a changed upstream
service. Anomalies are signals for people: they never block a request. Use
capabilities, guardrails and run limits for what an agent must not do.

```sh
kubectl kap anomalies -A --since 24h
```

Anomalies are also shown in the console, recorded as events on the Agent,
counted in metrics and raised as the `KapAgentAnomaly` alert.

### Service level objectives

`spec.slos` declares objectives for the agent, such as the proportion of model
calls that succeed or complete within a latency, of requests that are not
denied, or of runs that stay below a cost. With the Prometheus Operator, the
controller generates recording rules and burn rate alerts for them; see the
[SLO reference](reference/slos.md).

## Runs

A **run** is a single execution of an agent: one request of a Service agent, one
task of a Task agent, or one scheduled execution. Runs are the unit of
governance:

- limits (`spec.limits`) apply per run: steps, tool calls, tokens, cost,
  wall-clock duration, repeated identical calls and the depth of
  [delegation](#delegation-between-agents) to other agents. In a task or
  scheduled pod they cover the whole pod, even if the agent names runs itself, and
  Service agents can [serve one run at a time](#runs-per-pod) to the same effect;
- a run can be stopped individually without affecting other runs of the agent
  (see [Stopping a run](#stopping-a-run));
- every model call, tool call, agent call, egress connection and policy decision
  of a run is recorded as a **step** in the run's timeline. A run that makes no such
  request, like the task of the quickstart, has no record.

Runs and steps are high-volume records, so they are stored by the KAP server
rather than as Kubernetes objects. The server serves them through the
Kubernetes API, so they can be listed like other resources:

```sh
kubectl get runs.records.kap.dev -n team-a -l kap.dev/agent=triage
kubectl get steps.records.kap.dev -n team-a --field-selector step.decision.allowed=false
```

### Runs per pod

A pod of a Service agent works on every request at once unless the agent declares how
many runs it takes on at a time:

```yaml
spec:
  replicas: 3
  concurrency:
    maxRunsPerPod: 1
    maxWait: 10s     # optional; defaults to 30s
```

A request that would start another run waits until the pod has finished one, in the
order of arrival. After `maxWait`, or at once if 100 requests wait already, it is
answered with status `503` and `Retry-After`, and the connection is closed so that the
next attempt reaches another pod. Requests of a run that is in progress do not wait, nor
do [A2A](#delegation-between-agents) requests that read the agent card, or read or cancel
a task.

With `maxRunsPerPod: 1`, everything that the agent does during a request belongs to its
run:

- calls count toward the limits of the run even if the agent does not pass the run on, or
  names another one. Most frameworks that cannot attach headers to model calls need this
  for accurate limits when requests overlap;
- the agent can only act for the [user](#acting-for-users) whose request it serves;
- stopping the run stops all that the pod does for it.

The price is capacity: every pod serves one request at a time, including event streams
and calls that wait for an [approval](#approvals), so size `replicas` for the requests
that overlap. An agent whose calls lead back to itself waits for its own pod until
`maxWait` passes. Work that an agent continues after its response counts toward the next
run, and connections of other protocols than HTTP/1.x are not limited.

### Delegation between agents

Agents call each other over the Agent2Agent (A2A) protocol. Both sides declare
the relationship: the caller is granted the agent in `spec.agents`, and the
called agent declares its endpoint and admits its callers in `spec.a2a`.

```yaml
apiVersion: kap.dev/v1beta1
kind: Agent
metadata:
  name: planner
  namespace: team-a
spec:
  agents:
    - agent: researcher
      namespace: team-b       # optional; defaults to the agent's namespace
  # ...
---
apiVersion: kap.dev/v1beta1
kind: Agent
metadata:
  name: researcher
  namespace: team-b
spec:
  a2a:
    url: http://researcher.team-b.svc:8080
    callers:                  # optional; defaults to every agent of the namespace
      - namespace: team-a
        agent: planner
  # ...
```

A call starts a run of the called agent with its own limits and budget. The
run records its **parent**, the **root** run at the start of the delegation and
its **depth**, so that every action can be traced to the request that caused it,
across agents and namespaces. Policies can use the depth and the calling agent
in [conditions](reference/policy.md#conditions), for example to allow fewer tools
to an agent when it acts for another agent.

To see everything that a request caused, with the cost of each run, read the
tree of its runs:

```sh
kubectl kap runs tree run-7f3a9c2e1b4d6a80 -n team-a
```

Chains of delegation are limited to a depth of 8 calls unless
`spec.limits.maxDelegationDepth` declares another limit, so that agents that keep
calling each other are stopped.

### Runtime events

The sidecar sees an agent's network requests, but not what happens inside its
container. On clusters that run Tetragon, the optional node agent adds
**runtime events** to the record: the programs an agent executes, the network
connections it opens, and its reads of credentials such as mounted Secrets and
service account tokens. Runtime events of task and scheduled agents appear in
the timeline of their run, between the model and tool calls that led to them.
Service agents handle many runs in one pod, so their runtime events are
recorded for the agent and pod. See the
[runtime events reference](reference/runtime-events.md).

### Audit log

The recorded steps of each agent form an append-only **audit chain**: every
step is linked to the previous one by a cryptographic hash, and the server
periodically signs the latest hash of each chain. An exported chain can be
verified independently of the server, so modifications, deletions and
reordering of recorded steps are detectable, also when they are made directly
in the database. Exporting a chain requires `get` on `agents/audit` in the
`records.kap.dev` group, which the built-in `admin` and `edit` roles grant. See the
[API reference](reference/api.md#audit-export).

### Evaluation scores

Records show what an agent did, not whether it did it well. People and evaluation
tools add that judgment as scores: a run can be scored in several respects, such as
`helpfulness` or `accuracy`, each from 0, the worst, to 1, the best.

```sh
kubectl kap runs score run-7f3a9c2e1b4d6a80 helpfulness=0.8 --comment "missed the attachment"
```

Evaluators use the [API](reference/api.md#score-a-run) with an identity of the cluster.
A typical evaluator is a scheduled job that lists recent runs, has a model grade them
and records the grades; an application can also record the feedback of its users. The
`kap-run-evaluator` ClusterRole grants what an evaluator needs:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: quality-judge
  namespace: team-a
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kap-run-evaluator
subjects:
  - kind: ServiceAccount
    name: judge
    namespace: evals
```

Each score records who gave it, and an agent cannot score its own runs. Scores are
kept as long as the run. They are not part of the [audit log](#audit-log), because
they are opinions about a run rather than its record.

### Stopping a run

To stop a run, annotate its agent with `stop.kap.dev/<run ID>`; the value is the
reason reported to the agent:

```sh
kubectl annotate agent refunds stop.kap.dev/run-7f3a9c2e1b4d6a80="refund loop under investigation"
```

Every sidecar of the agent receives the annotation within seconds and denies
all further model calls, tool calls and egress connections of the run with the
`kap_run_limit_exceeded` error. Other runs of the agent are not affected.
Stopping is final for the run; removing the annotation only prevents the stop
from applying to runs that have not been seen yet. Remove stop annotations once
the run has ended. Run IDs appear in step events, and callers of a Service
agent receive the ID of the run that handled their request in the
`X-Kap-Run-Id` response header.

To stop all runs of an agent at once, suspend or quarantine the agent instead.

## Capabilities and guardrails

Authorization of every request an agent makes combines two layers.

**Capabilities** are declared on the Agent and grant access. Anything that is not
granted is denied:

```yaml
spec:
  models:
    - provider: openai          # a ModelProvider in the namespace
      allow: ["gpt-5-mini"]     # optional; empty means all models
  tools:
    - server: tickets           # a ToolServer in the namespace
      allow: ["search_*"]       # optional; empty means all tools
  agents:
    - agent: researcher         # an Agent that serves A2A and admits this agent
  egress:
    allowedHosts: ["status.example.com", "*.githubusercontent.com"]
```

**Guardrails** are declared in **AgentPolicy** objects and restrict what granted
agents may do. A policy selects agents by label and contains rules that match
requests by operation and target, optionally with a CEL condition over the
request, the run and the agent:

```yaml
rules:
  - name: ops-project-only
    action: Deny
    match:
      tools: ["jira/create_issue"]
    when: request.tool.arguments.project != "OPS"
```

`kubectl kap policy simulate` tells which requests of the past a policy would have denied.
Policies can also run in `DryRun` mode to observe their effect before enforcing them,
and rules with the `Audit` action record matches without denying. See the
[policy reference](reference/policy.md) for the full semantics.

### Approvals

Rules with the `RequireApproval` action hold the tool calls they match until a
person decides them:

```yaml
rules:
  - name: large-refunds
    action: RequireApproval
    match:
      tools: ["payments/refund"]
    when: request.tool.arguments.amount > 100
    message: Refunds over $100 need the approval of the finance team.
    approval:
      timeout: 30m
      reviewers:
        - kind: Group
          name: finance
```

The sidecar holds the call and creates an **approval**, which records the
agent, the run, the tool and its arguments. Reviewers find pending approvals
in the console, with `kubectl kap approvals`, or in notifications that the
rule's `approval.webhooks` receive, such as a chat channel, and decide them:

```sh
kubectl kap approvals -n shop
kubectl kap approve 3f9c2a7b1e0d4c5a -n shop --reason "verified with the customer"
```

An approved call proceeds to the tool server. A denied call, or one that no
reviewer decides within the timeout, is answered with an error result that
tells the agent's model why, so the agent can adapt. Each approval allows a
single execution of exactly the call that was held: a different argument
needs another approval. When the agent gives up waiting, the approval stays
pending, and a retry of the same call in the same run waits on it rather than
creating another one.

Deciding requires the `update` permission on `approvals/approval` in the
namespace, which the `admin` role and the `kap-approval-reviewer` ClusterRole
grant, and, if the rule lists reviewers, membership in that list. The agent's
own service account can never decide its calls. Every request and decision is
recorded as an event on the Agent, in metrics and in the run's steps.

## Model providers and tool servers

A **ModelProvider** describes a model API endpoint (OpenAI-compatible or
Anthropic), the Secret that holds its API key, and per-model pricing used for
cost accounting.

A **ToolServer** describes a tool endpoint, currently an MCP server over
Streamable HTTP, and the Secret that holds its bearer token.

Agents never receive these credentials. The data plane adds them to requests on
the agent's behalf, which keeps credentials out of agent containers and forces
model and tool traffic through the platform's controls.

### Agent identity for tool servers

A tool server shared by several agents sees the same credential from all of
them. To let it authorize and audit requests per agent, set
`spec.identityToken`: the data plane then adds to every request a short-lived
token, signed by the platform, that identifies the calling agent, its pod and
the run of the request.

```yaml
apiVersion: kap.dev/v1beta1
kind: ToolServer
metadata:
  name: billing
spec:
  url: http://billing.tools.svc:8080/mcp
  identityToken: {}   # a Bearer token in the Authorization header
```

Tokens are JWTs signed with ES256 that expire after five minutes. Their
audience is `spec.identityToken.audience`, or the server's URL by default, and
their claims are:

```json
{
  "iss": "https://kap-server.kap-system.svc",
  "sub": "kap:agent:team-a:triage",
  "aud": ["http://billing.tools.svc:8080/mcp"],
  "iat": 1797760800, "nbf": 1797760800, "exp": 1797761100,
  "jti": "5f0c3a9e2b7d4c18a6e1f0b2c3d4e5f6",
  "kap.dev": {
    "namespace": "team-a",
    "agent": "triage",
    "serviceAccount": "kap-agent-triage",
    "pod": {"name": "triage-7c9f8d-x2kqz", "uid": "0b8c3c56-1f7e-4d2a-9b0e-6f5d4c3b2a19"},
    "run": "run-7f3a9c2e1b4d6a80"
  }
}
```

`run` is omitted for requests that do not belong to a run, such as session
initialization outside one. The tool server verifies tokens with the key set
that the KAP server publishes, without authentication, at
`https://kap-server.kap-system.svc/.well-known/jwks.json`; the OpenID Connect
discovery document is at `/.well-known/openid-configuration`. Tool servers
outside the cluster can use the same key set from the `kap-identity-jwks`
ConfigMap of the platform namespace.

A ToolServer that also has `credentialsRef` must name another header for the
token, which then carries the bare token:

```yaml
spec:
  credentialsRef: {name: billing-token, key: token}
  identityToken:
    header: X-Agent-Identity
```

If the data plane cannot obtain a token, the request fails with status 503 and
the `X-Kap-Error: kap_identity_unavailable` header, and does not reach the tool
server.

## Acting for users

A service agent serves many users, and tool servers with per-user permissions need to
know for whom a call is made. An **IdentityProvider** describes the OpenID Connect
provider of the organization. With it, the data plane authenticates the users of an
agent and calls tool servers on their behalf, so that a user reaches through the
agent only what the user may see without it.

```yaml
apiVersion: kap.dev/v1beta1
kind: IdentityProvider
metadata:
  name: corporate-login
spec:
  issuer: https://login.example.com/realms/corp
  claims:                     # optional
    username: preferred_username
    groups: groups
  tokenExchange:              # required to call tools on behalf of users
    clientID: support-agents
    clientSecretRef: {name: corporate-login, key: client-secret}
---
apiVersion: kap.dev/v1beta1
kind: Agent
metadata:
  name: account-assistant
spec:
  mode: Service
  users:
    identityProvider: corporate-login
    audiences: ["support-agents"]
    required: true            # optional; rejects requests without a user
  tools:
    - server: crm
  # ...
---
apiVersion: kap.dev/v1beta1
kind: ToolServer
metadata:
  name: crm
spec:
  url: http://crm-mcp.tools.svc:8080/mcp
  userToken:
    audience: crm
    scopes: ["crm.read"]
```

1. Clients send the user's token to the agent in the `Authorization` header. The
   sidecar verifies its signature, issuer, audience and lifetime, removes it, and
   passes the user's subject to the agent in the `X-Kap-User` header, which no client
   can set itself.
2. The run belongs to that user. Requests of other users that name the run are
   rejected.
3. When the agent calls a tool of the server, the sidecar exchanges the user's token
   at the identity provider (OAuth 2.0 Token Exchange, RFC 8693) for one that is
   limited to the tool server, and sends that token with the call. The tool server
   verifies it like any token of the provider.

The agent never receives a token, and the tool server never receives the one that the
user sent to the agent. The identity provider decides whether the client may act for
the user at the tool server, and with which scopes. Many providers exchange only
tokens that name the client among their audiences, as in the example above.

Calls to such a tool server are denied when there is no user to act for: outside a
request of a user, after the request ended, or once the user's token expired. The call
must also name its run, with the `X-Kap-Run-Id` header or the `baggage` header of the
inbound request, which OpenTelemetry instrumentation propagates. The data plane does
not guess the user of a call.

Calls [between agents](#delegation-between-agents) carry the user along if the called
agent has `spec.users` with the same issuer: the token is exchanged for the first of
its `audiences`. Policies can refer to the user and the user's groups in
[conditions](reference/policy.md#conditions).

Runs, steps and approvals record the user's issuer, subject and name, so that the
console, `kubectl kap runs --user` and the [API](reference/api.md#list-runs) answer
what agents did on behalf of a user.

| Field | Meaning |
|---|---|
| `Agent.spec.users.header` | Header with the user's token. Defaults to `Authorization`, where credentials of other schemes than Bearer are left to the agent. |
| `Agent.spec.users.forwardToken` | Leaves the token in the request for agents that verify it themselves. Such an agent can use the token wherever it is accepted. |
| `ToolServer.spec.userToken.header` | Header with the exchanged token. Defaults to `Authorization`; a server that also has `credentialsRef` or `identityToken` needs another one. |
| `ToolServer.spec.userToken.audience`, `resource`, `scopes` | What to request from the identity provider; at least one is required. |

## Budgets

An **AgentBudget** limits model spending over a calendar period (`Daily`,
`Weekly` or `Monthly`, aligned to UTC) for the agents it selects. A budget is
either `Shared` by all selected agents or applied `PerAgent`. Its limit is a
cost in US dollars, a number of tokens, or both.

```yaml
apiVersion: kap.dev/v1beta1
kind: AgentBudget
metadata:
  name: support-daily
spec:
  agentSelector:
    matchLabels:
      team: support
  period: Daily
  limit:
    cost: "25.00"
  alertThresholds: [50, 80]
  onExhausted: Block
```

When the limit is reached, further model calls of the selected agents fail
with `429` and the `kap_budget_exhausted` error until the period ends, or, with
`onExhausted: Alert`, continue while the budget only reports the overrun. The
budget's status shows the usage of the current period and an `Exhausted`
condition, and Kubernetes Events are raised when usage crosses an alert
threshold and when the limit is reached.

Budgets are enforced by the sidecars with leases of the budget that the server
allocates from its ledger, so they require the server to be connected to a
database; without one, enforced budgets deny model calls. A budget can be
exceeded by the cost of the calls in flight when it runs out. See
[ADR 0008](adr/0008-budget-ledger-with-leases.md).

### Model fallback

A budget can slow spending down before it stops it: with `modelFallback`, agents
continue on cheaper models once usage reaches a percentage of the limit, 80 by default.

```yaml
spec:
  period: Daily
  limit:
    cost: "25.00"
  modelFallback:
    atPercent: 80
    models:
      - provider: openai
        replace: ["gpt-5", "gpt-5.1*"]
        with: gpt-5-mini
```

- **The sidecar replaces the model in the request.** The agent needs no change; the
  response names the model that was called. Requests keep their other parameters, so
  choose a replacement that accepts them.
- **The first entry of the provider that matches the requested model applies.** Without
  `replace`, an entry applies to all other models of the provider.
- **Embeddings are never replaced**, because vectors of different models cannot be
  compared.
- **A fallback does not extend what an agent may call.** The agent needs a grant for the
  requested model and for the replacement, and policies apply to both. A call whose
  replacement is not allowed is denied. The budget reports a replacement that agents are
  not granted, or that has no pricing although the budget limits the cost, as
  `Ready=False` with the reason `ReplacementUnavailable`, before the fallback starts.
- **The limit stays in force.** With `onExhausted: Block`, calls to the cheaper model are
  blocked as well when the limit is reached. To let agents continue on the cheaper model
  instead, combine `atPercent: 100` with `onExhausted: Alert`.
- **Several budgets** can apply to an agent. Each replaces a model at most once, and can
  replace the model that another budget chose.

The condition `FallbackActive` and an Event tell when a budget replaces models. Steps
record the requested model and the budget; their cost is that of the model that was
called. Usage of other pods is taken into account with a delay of up to a minute and a
half, the interval in which sidecars renew their leases. See
[ADR 0026](adr/0026-model-fallback.md).

## Tasks

An **AgentTask** is a unit of work for a Task agent. The agent reads its `spec.input`
with a GET request to the address in the environment variable `KAP_TASK_URL`, which the
sidecar serves; see [Reading the task](reference/sidecar.md#reading-the-task). Unless the
agent has a [warm pool](#warm-pools), the variable `KAP_TASK_INPUT` contains the input as
well. The task
progresses through the phases `Pending`, `Running`, and then `Succeeded`,
`Failed` or `Terminated`. A task is terminated when it exceeds the agent's
`limits.maxDuration` or when the `kap.dev/terminate` annotation is set on it:

```sh
kubectl annotate agenttask triage-ticket-4711 kap.dev/terminate="runaway tool loop"
```

The task records the run ID, start and completion times, and the run's usage.
Its `Ready` condition is `True` while the task's pod runs and becomes `False`
when the task ends, with the outcome as its reason: `JobSucceeded` or
`SandboxSucceeded`, `JobFailed` or `SandboxFailed`, or `RunTerminated`. Read the result
of a finished task from its phase.

### Warm pools

By default a task waits for its pod to be scheduled and started. A **warm pool** keeps
pods of the agent running that wait for a task:

```yaml
spec:
  mode: Task
  runtime:
    runtimeClassName: gvisor   # optional
    warmPool:
      size: 3
```

Each task takes a sandbox out of the pool, which starts another one in its place. A
sandbox executes a single task and is deleted afterwards, so tasks are isolated from each
other as they are without a pool. If no sandbox is ready, the task starts in a new one.

- Warm pools need [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox)
  v1.0 or later with its extensions; see the
  [runbook](operations/runbook.md#warm-pools). Without it, the agent's condition
  `WarmPoolReady` is `False` with the reason `AgentSandboxNotInstalled`, and tasks run
  as Jobs.
- The agent must read its task from `KAP_TASK_URL`. Its containers start before the task
  exists, so `KAP_TASK_INPUT` is not set. Load libraries and connect to tools first, then
  read the task: the work done before does not delay it.
- `limits.maxDuration` counts from the creation of the task, not from the start of the
  pod.
- A change of the agent replaces the sandboxes that wait. Tasks that are created after the
  change wait for the new sandboxes.
- With a [rollout](#revisions-and-rollouts), the sandboxes run the stable revision, and
  the tasks of a candidate run as Jobs.
- Suspending the agent removes the waiting sandboxes.

`status.warmPool` shows how many sandboxes are ready. See
[ADR 0025](adr/0025-warm-pools.md).
