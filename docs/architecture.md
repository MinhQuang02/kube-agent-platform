# Architecture

Kube Agent Platform (KAP) is a governance layer that runs alongside agent
workloads on Kubernetes. It does not provide an agent framework: agents are
ordinary containers built with any framework, and KAP controls and records what
they do from the outside.

This page describes the target architecture. Components that are not yet
implemented are marked as such; the [roadmap](roadmap.md) tracks their progress.

## Components

```mermaid
flowchart TB
    subgraph cp [Control plane]
        controller[Controller manager]
        server[Server<br/>config distribution, ledger,<br/>credential broker, recorder, API]
        ui[Web console and CLI]
    end
    subgraph pod [Agent pod]
        init[kap-init<br/>traffic redirection]
        agent[Agent container]
        sidecar[kap-sidecar<br/>data plane]
    end
    subgraph node [Each node, optional]
        tetragon[Tetragon]
        nodeagent[kap-node-agent]
    end
    kube[(Kubernetes API)]
    db[(PostgreSQL)]

    controller <--> kube
    controller -- "inject" --> pod
    server <--> db
    ui -- "user's credential" --> kube
    kube -- "records.kap.dev" --> server
    agent -- "all TCP traffic" --> sidecar
    sidecar <-- "policies, limits, credentials,<br/>budget leases, events" --> server
    tetragon -- "exec, connect,<br/>file events" --> nodeagent
    nodeagent -- "runtime events" --> server
    sidecar --> ext[Model providers, MCP servers, allowed hosts]
```

| Component | Responsibility | Status |
|---|---|---|
| Controller manager | Reconciles the custom resources: agent workloads and identities, task Jobs, quarantine NetworkPolicies, status of providers, tool servers, policies and budgets; Prometheus rules of agent SLOs; issues and renews the platform's certificates | Available |
| Admission webhooks | Inject the data plane into agent pods and reject pods that could bypass it | Available |
| Sidecar (`kap-sidecar`) | Intercepts model, tool and egress traffic; authorizes requests; enforces run limits; accounts tokens and cost; emits step events | Available |
| Init container (`kap-init`) | Redirects the pod's TCP traffic to the sidecar with iptables | Available |
| Node agent (`kap-node-agent`) | Optional DaemonSet for clusters that run Tetragon: reports the process executions, network connections and file accesses observed in governed pods | Available |
| Server (`kap-server`) | Distributes configuration and credentials to sidecars; receives step events and runtime events, exposes agent metrics, records runs and serves them, with summaries and access graphs of the fleet, as the aggregated `records.kap.dev` API; exports runs as OpenTelemetry traces; allocates budget leases from its ledger; chains recorded steps into a signed audit log | Available |
| `kubectl kap` plugin | Run lists and timelines, run stop, suspend and quarantine, audit export and verification | Available |
| Web console (`kap-console`) | Fleet overview, agent details, run timelines, steps, access graphs, policies, budgets, audit verification and incident actions in the browser, as a client of the Kubernetes API with each user's credential | Available |

## Resource model

The controller turns declarative resources into Kubernetes objects:

| Resource | Objects managed by the controller |
|---|---|
| `Agent` (managed, `Service`) | ServiceAccount, Deployment |
| `Agent` (managed, `Scheduled`) | ServiceAccount, CronJob |
| `Agent` (managed, `Task`) | ServiceAccount |
| `Agent` (managed, `Task`, with a warm pool) | SandboxTemplate and SandboxWarmPool of [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) |
| `Agent` (managed, with a rollout) | AgentRevisions, and the candidate's Deployment of a `Service` agent |
| `Agent` (any, quarantined) | Deny-all NetworkPolicy |
| `AgentTask` | Job, or SandboxClaim if the agent has a warm pool |

Owned objects carry controller references and are applied with server-side
apply, so the controller only manages the fields it sets and objects are garbage
collected with their owner. Pods of an agent carry the label
`kap.dev/agent=<name>`.

Secrets referenced by ModelProviders, ToolServers and IdentityProviders are never
cached by the controller. It reads them on demand to verify that credentials exist, which
keeps Secret data out of its memory and limits its RBAC permission on Secrets to
`get`.

## Data plane

### Traffic interception

Each governed pod runs the sidecar as a native sidecar container. An init
container installs iptables rules that redirect all inbound and outbound TCP
traffic of the pod to the sidecar, except traffic of the sidecar's own user ID,
and reject every other outbound packet but DNS to the pod's nameservers. Because
the rules apply in the pod's network namespace, the agent cannot reach the
network without passing through the sidecar, whatever the protocol.

Admission webhooks protect this boundary. They drop the `NET_RAW` capability
from agent containers, and reject agent containers that run as the sidecar's
user ID, keep `NET_RAW` or request `NET_ADMIN`, run privileged, use the host
network, or share the process namespace with the sidecar.

A container can still take the sidecar's user ID without declaring it, through
its image or by changing its user at runtime. The sidecar watches the pod's
socket table for sockets of its user that it does not own; when it finds one,
it denies every further request of the pod and reports the pod to the server,
which quarantines the agent.

### Model traffic

The platform injects environment variables such as `OPENAI_BASE_URL` and
`ANTHROPIC_BASE_URL` that point agent SDKs at the sidecar:

```text
agent ──HTTP──▶ sidecar /llm/<provider>/... ──HTTPS──▶ provider base URL
```

The agent holds no API key. The sidecar authenticates to the provider with the
credential from the ModelProvider's Secret, which it receives from the server and
keeps only in memory. Direct HTTPS connections from the agent to model provider
hosts are denied by the egress rules, so the governed path is the only path.

For each model call the sidecar:

1. identifies the agent and the run;
2. authorizes the request against the agent's capabilities and guardrails;
3. checks the run's limits and reserves budget;
4. forwards the request and streams the response back without buffering,
   extracting token usage from the response or the final stream events;
5. computes the cost from the ModelProvider's pricing, commits it to the run and
   the budget, and emits a step event.

Denied requests receive an error in the provider's own response format, so agent
SDKs surface them as ordinary API errors. Denials and exceeded run limits use
status 403, which SDKs do not retry, and the `X-Kap-Error` response header names
the cause. Model listing endpoints return only the models granted to the agent.

### Tool traffic

MCP traffic to ToolServers is routed through the sidecar at `/mcp/<server>`. The
sidecar parses the JSON-RPC messages of the Streamable HTTP transport, filters
`tools/list` results to the tools the agent may use, and authorizes each
`tools/call`, including its arguments, before forwarding it with the
ToolServer's credential. Session management, server-initiated streams and other
methods are relayed unchanged.

ToolServers with `spec.identityToken` also receive, with every request, a
short-lived JWT signed by the platform that names the calling agent, its pod
and the run of the request. The sidecar obtains tokens from the server, which
issues them only for granted tool servers and sets the claims from the
sidecar's verified identity, and caches them per run. The server publishes the
verification keys at `/.well-known/jwks.json`. See
[ADR 0018](adr/0018-agent-identity-tokens.md).

ToolServers with `spec.userToken` are called on behalf of the user whose request the
agent serves:

```text
user ──token──▶ sidecar ──X-Kap-User──▶ agent ──▶ sidecar /mcp/<server> ──exchanged token──▶ tool server
                   └──────────── keys, token exchange ───────────▶ identity provider
```

The sidecar verifies the user's token on the inbound request, binds the run to the
user, and exchanges the token at the organization's identity provider for one that is
limited to the tool server. It does so itself, so that users' tokens never pass
through the platform's shared components. See
[ADR 0022](adr/0022-delegated-user-identity.md).

A denied tool call is answered by the sidecar with a tool result marked
`isError` that states the reason. The agent's model reads the reason as the
outcome of the call and can choose another course of action, whereas a protocol
error would typically be retried or abort the run. JSON-RPC batches that contain
tool calls are rejected, so every call is authorized and recorded individually.

### Agent traffic

Calls to other agents over the Agent2Agent (A2A) protocol are routed through the
sidecar at `/a2a/<agent>`:

```text
agent ──▶ sidecar /a2a/<agent> ──token──▶ sidecar of the called agent ──X-Kap-Caller──▶ called agent
```

The sidecar of the calling agent authorizes each message against `spec.agents`,
the guardrails and the limit of the delegation depth, and adds an identity token
with the called agent as its audience. The server issues the token only if the
called agent admits the caller in `spec.a2a`. The sidecar of the called agent
verifies the token and removes it, starts a run that is linked to the run that
made the call, and names the caller in a header that no other client can set.
Agent cards are relayed with their URLs pointing at the sidecar, so clients
that discover an agent from its card stay on the governed path. See
[ADR 0021](adr/0021-agent-to-agent-calls.md).

### Egress

Other outbound connections are authorized by host. For TLS connections the host
is taken from the Server Name Indication of the ClientHello, so no decryption is
needed. Connections to hosts outside `spec.egress.allowedHosts` are refused and
recorded.

### Configuration distribution

Each sidecar receives a configuration bundle from the server: its Agent, the
AgentPolicies that select it, the ModelProviders, ToolServers and IdentityProvider
it uses, and the credentials they reference. The sidecar long-polls the server over HTTPS
with the version of the bundle it enforces; the server answers as soon as the
version changes, so updates such as a quarantine take effect within seconds.

The sidecar authenticates with a projected service account token issued for the
`kap-server` audience and bound to its pod. The server validates the token with
the TokenReview API, verifies that the pod still exists and runs as the expected
service account, and serves only the bundle of the pod's agent. Credentials
therefore reach only sidecars of agents granted the corresponding provider or
server, and they are held only in memory.

The grants and limits of an agent with a rollout come from the AgentRevision that the
pod runs, which the server reads from the pod's `kap.dev/revision` label. Only the
stable revision, the candidate and the revision that is being replaced are accepted;
other pods receive the configuration of the stable revision. See
[ADR 0023](adr/0023-agent-revisions.md).

A sidecar is not ready, and denies all requests, until it has received a
bundle. When the server becomes unreachable, it keeps enforcing the last bundle
it received. The controller issues the certificate authority and the server's
serving certificate into the `kap-ca` and `kap-tls` Secrets of the platform
namespace and renews them before they expire. See
[ADR 0010](adr/0010-configuration-distribution.md).

## Runs

How a run is identified depends on the agent's mode:

| Mode | Run identity | Requires agent changes |
|---|---|---|
| `Task`, `Scheduled` | The pod UID: each pod executes exactly one run | No |
| `Service` | A run ID created by the sidecar for each inbound request and propagated to outbound calls through W3C `traceparent` and `baggage` headers | No, if the agent propagates trace context (as OpenTelemetry instrumentation does) or handles one request at a time |

A call from another agent also starts a run, which is linked to the run that
made the call and to the run at the root of the chain, and which continues until
the A2A task that it created is finished. The links let the records API return
the tree of runs that one request caused, across agents and namespaces.

Agents that manage runs themselves can set the run ID explicitly with the
`X-Kap-Run-Id` request header or the `kap.run.id` baggage member. Requests of a
service agent that cannot be attributed to a run form a run of their own. An agent that
declares `spec.concurrency.maxRunsPerPod: 1` serves one run at a time, so that every
request it makes meanwhile belongs to that run.

The sidecar keeps the state of active runs, enforces per-run limits locally, and
stops a run by rejecting its further requests. Operators stop a run with a
`stop.kap.dev/<run ID>` annotation on the agent, which reaches every sidecar of
the agent with its configuration bundle. For task runs the controller can also
delete the Job, and Kubernetes enforces `maxDuration` independently through the
Job's `activeDeadlineSeconds`.

## Budgets

Budgets span many sidecars, so the server keeps the authoritative ledger of
each budget, subject and period in PostgreSQL. A sidecar holds a lease of every
budget that applies to its agent: an allocation that it spends locally, so model
calls do not wait for the server. When the allocation runs low, the sidecar
renews the lease and reports its cumulative consumption, which makes retries
safe. Allocations shrink as the budget approaches its limit and are serialized
per ledger, so concurrent sidecars can exceed a limit only by the calls they
admit before their allocation is spent. Expired leases return their unused
allocation. The server reports usage, exhaustion and threshold alerts in the
AgentBudget's status and Events. See
[ADR 0008](adr/0008-budget-ledger-with-leases.md).

With each lease the server reports the usage of all pods and the limit. If the budget
has a model fallback, the sidecar adds what it consumed since, and replaces the model of
a call once the sum reaches the configured percentage of the limit. The replacement is
authorized like a model that the agent requested. See
[ADR 0026](adr/0026-model-fallback.md).

## Observability

Sidecars emit a structured event for every step: model calls with token usage
and cost, tool calls, egress connections, and policy decisions with the matching
rules. Each sidecar logs its events and sends them in batches to the server over
the authenticated channel it uses for configuration. The server sets the
namespace, agent and pod of every event from the caller's verified identity, so
a compromised pod cannot report events on behalf of another agent. Sidecars
buffer events in memory while the server is unreachable and drop the oldest
when the buffer is full; event delivery never delays the agent's requests. What an
agent puts into a request cannot keep steps out of the records: text is limited to what
the database can store, and an event that it still rejects is recorded in a reduced
form.

The server derives Prometheus metrics from the events, which the platform's
alerting rules and Grafana dashboards of the fleet, each agent and the
platform build on; see the [metrics reference](reference/metrics.md). When connected to PostgreSQL, it
also records every step and maintains a summary of each run: its time span,
step counts by kind, denials, tokens and cost. Steps are stored in daily
partitions that are dropped after the retention period, and steps carry IDs, so
a batch that a sidecar delivers again after a failure is recorded once.
Batches that arrive while others are being written are written together in one
transaction, so that the number of transactions does not grow with the number of
sidecars.

Recording also totals, in the same transaction, the steps of every agent per
hour and its allowed and denied requests per model, tool and host per day, so
that fleet summaries and access graphs read a few hundred rows per agent
instead of aggregating runs or steps.

The server computes the access graph of an agent on request from its informer
caches and these totals: its grants, the credentials of its providers and tool
servers, the secrets mounted into its pods, and the RBAC rules that apply to
their service accounts, compared with its observed use. Field selectors on
access graphs answer which agents can reach a model, tool, host or secret. See
[ADR 0015](adr/0015-access-graphs.md).

Users read runs, steps, audit chains and agent summaries through the aggregated API
`records.kap.dev/v1beta1`, which the server registers with the Kubernetes API
server's aggregation layer. The API server authenticates users with any of its
methods and proxies their requests with their identity, which the server
accepts only from the API server's front proxy certificate; both authorize the
request with the cluster's RBAC rules. kubectl lists runs and steps as tables
(`kubectl get runs.records.kap.dev`). See the [API reference](reference/api.md)
and [ADR 0012](adr/0012-records-api-aggregation.md).

### Audit log

Recorded steps form a tamper-evident audit log. In the transaction that records
a step, the server appends it to the hash chain of its agent: each record holds
a sequence number, the hash of the previous record and the SHA-256 hash of the
step's canonical JSON encoding chained to it. Every five minutes the server
signs the head of each chain that advanced with an Ed25519 key, which the
controller keeps in the `kap-audit-key` Secret and whose public keys it
publishes, including those of earlier rotations, in the `kap-audit-public-keys`
ConfigMap of the platform namespace.

Users who may get `agents/audit` in the `records.kap.dev` group, granted by
the built-in `admin` and `edit` roles, export an agent's chain with its steps and
checkpoints. Verification recomputes the chain and checks the checkpoint
signatures, which detects steps or records that were modified, deleted,
inserted or reordered, including by someone with write access to the database.
Retention removes the oldest records of each chain, so the remaining records
stay verifiable. See [ADR 0009](adr/0009-tamper-evident-audit-log.md) and the
[API reference](reference/api.md#audit-export).

### Traces

The server exports every run as an OpenTelemetry trace to the OTLP endpoint
configured in the optional `kap-otel` ConfigMap or Secret. A run is an
`invoke_agent` span with a child span per step, named and attributed following
the semantic conventions for generative AI (`chat`, `execute_tool`) and, for
egress connections, the network conventions; denials set the span status to
`ERROR` with the deciding layer, policy and rule. When a request to a service
agent carries a W3C trace context, the run joins the caller's trace. Otherwise
trace and span IDs are derived from the run and step IDs, so all server
replicas produce consistent traces. See the [tracing reference](reference/tracing.md)
and [ADR 0013](adr/0013-run-traces.md).

### Service level objectives

Agents declare SLOs over the indicators that the server's metrics provide:
availability and latency of model and tool calls, denials, tool errors and run
cost. The controller turns them into a PrometheusRule in the agent's namespace
with error ratio and error budget recording rules and multi-window,
multi-burn-rate alerts. See the [SLO reference](reference/slos.md) and
[ADR 0014](adr/0014-slo-rules.md).

By default only metadata is recorded: models, tools, token counts, decisions and
timings. Recording of prompts, completions and tool arguments is enabled per
agent with `spec.observability.payloadCapture: Full`. The server removes credentials
and configured patterns before it records them, see
[Recorded content](reference/recorded-content.md).

### Runtime events

On clusters that run Tetragon, the optional node agent records what agents do
inside their containers. It follows Tetragon's JSON export on its node and
keeps the program executions of governed pods, and the network connections
and credential and system file accesses traced by the platform's
`kap-agent-runtime` TracingPolicy. It sends them in batches to the server,
authenticated as the node agent's service account. The server accepts events
only for governed pods on the caller's node and attributes them to the pod's
agent: for task and scheduled agents to the pod's run, since each pod executes
one run, and for service agents to the pod. Runtime events are recorded as
steps of the kinds `ProcessExec`, `NetworkConnect` and `FileAccess`, so they
appear in run timelines, audit chains and traces, but they are counted apart
from the governed requests that run limits and SLOs measure. See the
[runtime events reference](reference/runtime-events.md) and
[ADR 0016](adr/0016-runtime-events.md).

## Security model

KAP assumes that agent code is untrusted: it may be buggy, manipulated through
prompt injection, or compromised. The design therefore:

- enforces every control outside the agent process;
- keeps model and tool credentials away from agent containers;
- identifies agents to tool servers with tokens that the platform signs, so
  that agents cannot claim another identity;
- denies by default: only capabilities declared on the Agent are granted;
- treats policy evaluation errors as denials for `Deny` rules;
- provides quarantine through NetworkPolicy, which is independent of the sidecar;
- records decisions in a tamper-evident audit log;
- runs agents in a sandboxed runtime set with `spec.runtime.runtimeClassName`;
  [gVisor and Kata Containers](reference/injection.md#sandboxed-runtimes) are
  tested end to end.

The [threat model](security/threat-model.md) lists the threats these measures
address and the risks that remain.

The web console has no permissions of its own on agents or records: it
forwards each user's requests to the Kubernetes API server with the user's
credential, so the API server authorizes and audits them. See the
[web console reference](reference/console.md).

The controller and server run with the minimum RBAC permissions they need, as
non-root users with read-only root filesystems, in a namespace that enforces the
`restricted` Pod Security Standard. The optional node agent reads Tetragon's
root-owned export files, so it runs as root, without capabilities and with a
read-only root filesystem, in a separate namespace.
