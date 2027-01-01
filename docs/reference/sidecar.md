# Sidecar reference

The sidecar (`kap-sidecar`) is the data plane of a governed pod. It authorizes
the agent's model calls, tool calls, calls to other agents and outbound
connections, enforces run limits, accounts tokens and cost, and emits a step
event for every governed request. This page describes its listeners, endpoints, configuration and the
responses agents receive when a request is denied.

## Listeners

| Default address | Purpose |
|---|---|
| `127.0.0.1:15000` | Explicit proxy for model providers, tool servers and other agents. Agents reach it through `OPENAI_BASE_URL`, `ANTHROPIC_BASE_URL` and the URLs of MCP servers and A2A agents. |
| `127.0.0.1:15001` | Receives the pod's redirected outbound TCP connections. |
| `:15006` | Receives the pod's redirected inbound TCP connections and relays them to the agent. |
| `:15020` | Health and status endpoints. |

The explicit proxy and the outbound listener bind to the loopback interface, so
only containers of the pod can use them. The outbound listener refuses
connections that were not redirected to it.

## Explicit proxy endpoints

### `/llm/<provider>/<path>`

Forwards a call to the API of the ModelProvider named `<provider>`. The path is
appended to the provider's base URL, so `OPENAI_BASE_URL` is set to
`http://127.0.0.1:15000/llm/<provider>` for OpenAI-compatible providers and
`ANTHROPIC_BASE_URL` to the same form for Anthropic providers.

| Provider type | Governed endpoints |
|---|---|
| `OpenAI` | `POST /chat/completions`, `POST /responses`, `POST /embeddings`, `GET /models` |
| `Anthropic` | `POST /v1/messages`, `POST /v1/messages/count_tokens`, `GET /v1/models` |

Other endpoints are rejected. The sidecar removes credentials sent by the agent
and authenticates with the ModelProvider's credential. For streamed OpenAI chat
completions it requests usage reporting in the final stream event, so that token
usage is available for every call. Model listings contain only the models
granted to the agent.

### `/mcp/<server>[/<path>]`

Relays the MCP Streamable HTTP transport of the ToolServer named `<server>`.
`tools/call` requests are authorized individually, `tools/list` results are
filtered to the granted tools, and other messages are relayed unchanged. `GET`
and `DELETE` requests, which open event streams and end sessions, are relayed
without a body; other methods are rejected. The path is appended to the URL of
the ToolServer and must stay below it.

For ToolServers with `spec.identityToken`, every request, including session
initialization and event streams, carries an identity token of the agent and
the request's run in the configured header. The sidecar requests tokens from
the server and caches them per tool server and run until a minute before they
expire. When no token can be obtained, the sidecar answers with status `503`,
a JSON-RPC error and `X-Kap-Error: kap_identity_unavailable`, without
contacting the tool server.

For ToolServers with `spec.userToken`, a tool call carries a token of the user of its
run in the configured header, which the sidecar obtains from the identity provider
by exchanging the token that the user sent to the agent. A value that the agent sets
is removed. Exchanged tokens are cached in memory until a minute before they expire,
and never beyond the lifetime of the user's own token. The call is denied, without
contacting the tool server, if

- the request does not name its run with the `X-Kap-Run-Id` or `baggage` header,
- the run is not in progress or has no user,
- the user's token has expired, or
- the identity provider refuses the exchange; the reason contains its error code.

If the identity provider cannot be reached or answers with an error of its own, the
call fails with status `503` and `X-Kap-Error: kap_identity_unavailable`. Other
requests of the MCP session, such as `initialize` and `tools/list`, carry a token if
they name the run of a user, and none otherwise.

### `/a2a/<agent>[/<path>]`

Relays the Agent2Agent (A2A) protocol, in its JSON-RPC and HTTP+JSON bindings
and versions 0.2 to 1.0, to the agent named `<agent>` in `spec.agents`. The path
is appended to the `spec.a2a.url` of the called agent and must stay below it.
A2A clients can use the URL as the base URL of the agent, from which they read
its card.

| Request | Handling |
|---|---|
| Sending a message, and methods that the sidecar does not know | An `AgentCall`: authorized by grants and guardrails, counted against the run's limits, and recorded as a step |
| Agent cards | Relayed with the URLs of the interfaces pointing at the sidecar. Interfaces of other bindings, such as gRPC, and signatures, which no longer match, are removed |
| Reading, listing, subscribing to and canceling tasks, and their push notification settings | Relayed unchanged if the agent may call the other agent |
| JSON-RPC batches and paths that are not part of the protocol | Rejected |

Credentials that the agent sends to the other agent are relayed, unlike those
sent to model providers and tool servers. The sidecar adds an identity token in
the `X-Kap-Identity` header, which names the agent, its run and the
[chain of delegation](../concepts.md#delegation-between-agents), and which the
sidecar of the called agent verifies and removes. If the agent sends no
`traceparent` header, the sidecar adds one, so that the spans of the called agent
join the trace of the run.

If the run has a user, and `spec.users` of the called agent names a provider with the
same issuer, the sidecar also exchanges the user's token for the first audience of the
called agent, and sends the result in the header in which that agent expects it. It
replaces a value that the agent sets.

The step of a call records the task, its last state in the response and the run
of the called agent that handled the message.

### Held tool calls

A `tools/call` request that an enforced `RequireApproval` rule matches is held
until a reviewer decides it; see [Approvals](../concepts.md#approvals). The
sidecar requests the approval from the server, then:

- if the agent accepts `text/event-stream`, answers with an event stream at
  once: a `: waiting for approval <id>` comment every 15 seconds keeps the
  request alive, and, when the request carries `_meta.progressToken`, a
  `notifications/progress` message accompanies each comment. The
  `X-Kap-Approval` response header carries the approval ID. The tool result,
  or the denial, is the last event of the stream;
- otherwise, holds the request without a response until the decision.

An approved call is forwarded to the tool server once it passes the run's
limits. A call that is denied, expires or is canceled is answered with a tool
result with `isError: true` and the reason. The sidecar cancels a pending
approval when the call's run is stopped or the agent is suspended,
quarantined or locked down. When the agent closes a held request, the approval
stays pending: a retry of the same call in the same run waits on the same
approval, and proceeds at once if it was approved meanwhile. The server cancels
an approval that is still pending when the run ends, since no call can use it.

Keepalives do not extend client timeouts that bound the total duration of a
request, which some MCP client libraries apply, often 30 or 60 seconds. When
such a client gives up, the call is recorded as not executed, the model sees a
timeout error, and agents typically call the tool again: the retry waits on the
pending approval. Raise the client's request timeout for tools that require
approval if the agent should wait for the decision in one call.

### Reading the task

`GET /task`, whose address is in the environment variable `KAP_TASK_URL`, returns the
input of the AgentTask that the pod executes. The response arrives as soon as the pod
has a task: at once in the pod of a Job, and when a task claims the sandbox in a
[warm pool](../concepts.md#warm-pools).

```sh
input=$(curl --silent --fail "$KAP_TASK_URL")
```

| Response | Meaning |
|---|---|
| `200` | The body is `spec.input` of the task as plain text, and the header `X-Kap-Task` its name. Every further request returns the same task. |
| `204` | The pod had no task within the duration of the query parameter `wait`, for example `?wait=30s`. Without the parameter, the request waits for any length of time. |
| `404` | The agent is not a `Task` agent. |
| `503` | The sidecar has no configuration yet. |

Set no read timeout in the HTTP client, or repeat requests with `wait`. While the server
cannot be reached, the request keeps waiting. Reading the task is not a step of the run.
It restarts the duration of the run, so that `limits.maxDuration` does not count the time
in which the pod waited.

## Run attribution

Each model call, tool call, agent call and egress connection belongs to a run:

1. the run named by the `X-Kap-Run-Id` request header;
2. otherwise the run named by the `kap.run.id` member of the W3C `baggage`
   header;
3. otherwise, for service agents, the run of the inbound requests in flight and
   of the A2A tasks in progress, if they all belong to one run;
4. otherwise, for task and scheduled agents, the run of the pod, identified by
   the pod UID;
5. otherwise a run of its own, which ends with the call; egress connections
   outside any run belong to no run.

For service agents the inbound listener creates a run for every HTTP request
that does not name one, and passes its ID to the agent in the `X-Kap-Run-Id`
header and in `baggage`. The response to the caller carries the run ID in the
`X-Kap-Run-Id` header; a value set by the agent is replaced. A run created for a
request ends when the response is complete. Runs named by the caller or by the
agent end after `--run-idle-timeout` without requests; a run with a request in
progress, such as a tool call that is held for approval, is not idle.

In a task or scheduled pod, the run of the pod ends when the sidecar stops, and
so does every run that the agent named and that is still active. `spec.limits`,
loop detection and the totals that policies read, such as `run.cost`, cover the
whole pod: the work of runs that the agent names counts toward the run of the pod
too, so naming runs does not extend the limits. Stopping the run of the pod stops
all of them.

With `spec.concurrency.maxRunsPerPod: 1`, the same holds for a service agent while it
serves a run: the work of every run that the agent names counts toward the run that is
served as well.

When a run ends, the sidecar emits a `RunEnded` step with the run's usage if
the run made any governed request, allowed or denied, so that runs whose every
request was denied are recorded as ended too. Runs that a message of another
agent started are recorded even if they made no request.

`kubectl port-forward` connects to the pod's loopback interface, which bypasses
the inbound listener: requests sent through it are not runs, and each model or
tool call they cause is a run of its own. `spec.a2a.agentsOnly` does not apply to
them.

The requests of the HTTP probes and lifecycle hooks that the pod's containers
declare are relayed without a run.

If the agent does not accept connections, for example because its container has
stopped while the pod terminates, requests are answered with `502` and the
connection is closed, so that clients with persistent connections reach another
pod with their next request.

When the inbound request that starts a run carries a valid W3C `traceparent`
header, the sidecar records it in the `traceParent` field of every step of the
run, so that the run's spans join the caller's trace; see the
[tracing reference](tracing.md). The `RunEnded` step reports the time the run
started in `runUsage.startedAt`.

### Waiting for the pod

With `spec.concurrency`, the inbound listener admits requests while the agent works on
fewer than `maxRunsPerPod` runs:

| Request | Handling |
|---|---|
| Of a run that the agent works on | Relayed |
| A2A request that reads the agent card, or reads, follows or cancels a task, if the agent declares `spec.a2a` | Relayed |
| Probe or lifecycle hook of the pod | Relayed |
| Any other | Relayed if the agent may work on another run; otherwise it waits up to `maxWait`, and is then answered with `503`, `X-Kap-Error: kap_busy`, `Retry-After: 1` and `Connection: close` |

The agent works on a run while a request of it is served, until the response is complete
or the client disconnects, and while an A2A task of the run is in progress. A task that
waits for input or authentication frees its place; the message that continues it waits
like any other. The sidecar learns the state of a task from the responses to clients, so
a task that no client follows keeps its place until `--run-idle-timeout` passes without
activity.

Callers are authenticated before their requests wait. The duration of a run starts when it
is admitted. At most 100 requests wait per pod; further ones are answered at once.

### Users

With `spec.users`, the inbound listener authenticates the user of a request before it
starts or joins a run:

| Request | Handling |
|---|---|
| Valid token | Relayed without the token, unless `forwardToken` is set, and with the user's subject in the `X-Kap-User` header |
| No token, or credentials of another scheme than Bearer in the `Authorization` header | Relayed without a user, or answered with `401` if `required` is set |
| Invalid or expired token, or several values of the header | `401` |
| Provider's keys not available, or an IdentityProvider that does not exist | `503` |
| Token of another user than the run that the request names, or no token for a run with a user | `403` |

Tokens must be JWTs that the provider signed with an asymmetric algorithm, with the
issuer, one of `audiences`, a lifetime and a subject of up to 255 printable ASCII
characters. Clocks may differ by 30 seconds. Tokens that are bound to a key of the
client (`cnf`) are rejected, because the sidecar cannot check the binding. The keys are
read from the provider and refreshed when a token names an unknown key; known keys
remain in use while the provider is unavailable.

The sidecar removes the `X-Kap-User` header from every request that a client or
another agent sends, with or without `spec.users`. With `required`, inbound connections
of other protocols than HTTP/1.x, including TLS, are closed. The HTTP requests of the
pod's probes and lifecycle hooks remain available.

A user is bound to the run until the run ends. A further request of the same user for
the run replaces the token if the new one expires later. Steps record the user's
issuer, subject and, if the IdentityProvider names a claim for it, name in the `user`
field. Calls carry a token of the user only while the agent works on the run, not for a
request that merely reads a task or while the run's task waits for the user.

### Calls from other agents

A request of another agent carries the identity token that the sidecar of that
agent added. The inbound listener verifies the token with the public keys of the
server, checks that `spec.a2a` admits the calling agent, and removes the token.

- The request starts a run of its own, regardless of the run ID it names. The run
  is linked to the run that made the call, the run at the root of the chain, and
  has the depth of the chain.
- The agent receives the calling agent in the `X-Kap-Caller` header, in the form
  `<namespace>/<name>`. The sidecar removes this header from every other request,
  so the agent can rely on it.
- Requests with a token that is not valid, or of an agent that is not admitted,
  are answered with `403`, and with `503` if the token cannot be verified because
  the server's keys were never received.

With `spec.a2a.agentsOnly`, requests without a token are answered with `403` as
well, and inbound connections of other protocols than HTTP/1.x, including TLS,
are closed. The HTTP requests of the pod's probes and lifecycle hooks remain
available. Ports listed in `kap.dev/exclude-inbound-ports` bypass the sidecar and
hence this protection.

If an agent answers a message with an A2A task that is not finished, the run
stays open until a response reports a final state of the task, or until
`--run-idle-timeout` passes without activity. Requests that refer to the task
belong to the same run if they come from the same calling run, or both from
users; a message of another run starts a new run, which continues the task.
While the task waits for input or authentication, other work of the agent is not
attributed to the run.

An agent that serves several requests at a time and does not propagate the run
ID makes requests that could belong to any of its runs. Limits on the depth of
delegation, and the conditions `run.depth` and `run.caller`, then use the longest
chain among the runs in progress, so that such an agent cannot escape them.

## Denials

| Cause | Model calls | Tool calls | Agent calls | Plain HTTP egress | Other egress |
|---|---|---|---|---|---|
| Capability, guardrail or agent state | `403` in the provider's error format | Tool result with `isError: true` | A2A error | `403` | Connection closed |
| Run limit or stopped run | `403` in the provider's error format | Tool result with `isError: true` | A2A error | `403` | Connection closed |
| Approval denied, expired, canceled or unavailable | — | Tool result with `isError: true` | — | — | — |
| Budget exhausted or not verifiable | `429` in the provider's error format | — | — | — | — |
| Malformed request | `400` | JSON-RPC error | `400`, or an A2A error | — | — |
| Upstream unreachable | `502` | JSON-RPC error | A2A error | `502` | Connection closed |
| No user to act for, or refused by the identity provider | — | Tool result with `isError: true` | A2A error | — | — |
| Identity token or token of the user unavailable | — | `503` with a JSON-RPC error | A2A error | — | — |

An A2A error is a JSON-RPC error with status `200` and the code `-32050` for
denials, sent as an event if the agent requested a stream; in the HTTP+JSON
binding, it is an error object with status `403`, `502` or `503`.

The bodies of model, tool and A2A requests must have a single meaning for every JSON
parser, since the sidecar authorizes what it reads and forwards what it
received. Malformed requests therefore include bodies in which an object repeats
a name, several names of a message differ only by case, dashes or underscores
from the same known field, or two arguments of a tool call differ only by case.

Upgrades to other protocols, such as WebSocket, are not available on the model,
tool and agent endpoints: the sidecar relays such requests without the upgrade.

The `X-Kap-Error` response header identifies the cause:

| Value | Meaning |
|---|---|
| `kap_denied` | A capability, a guardrail or the agent's state denied the request. |
| `kap_run_limit_exceeded` | The run reached a limit or was stopped. |
| `kap_budget_exhausted` | An enforced AgentBudget of the agent is exhausted, or its lease could not be obtained from the server. |
| `kap_bad_request` | The request could not be parsed or targets an unsupported endpoint. |
| `kap_upstream_error` | The upstream server could not be reached. |
| `kap_identity_unavailable` | No identity token, or token of the user, could be obtained for a call to another agent or a tool server that requires one, or the token of a calling agent or user could not be verified. |
| `kap_unauthenticated` | An inbound request carried no valid token of a user. |
| `kap_user_required` | The call must be made on behalf of a user, and there is none, the user's token has expired, or the identity provider does not permit the agent to act for the user. |
| `kap_busy` | The pod works on as many runs as `spec.concurrency` allows, and did not finish one in time. |
| `kap_not_approved` | A tool call that requires approval was denied by a reviewer, expired, was canceled, or could not be submitted for approval. Held calls answered with an event stream carry no header. |

## Egress authorization

Outbound connections are authorized by host name against
`spec.egress.allowedHosts` and guardrails with `Egress` rules:

- for TLS, the host is the server name of the ClientHello, and the sidecar
  connects to that name rather than to the original destination address;
- for plain HTTP/1.x, every request is authorized by its `Host` header;
- for other protocols, and TLS without a server name, the host is the
  destination IP address.

The sidecar waits up to one second for the first bytes of a connection. A
connection on which the client sends nothing, as in protocols where the server
speaks first, is then authorized by its destination address.

## Admin endpoints

| Endpoint | Response |
|---|---|
| `GET /healthz/live` | `200` while the process runs. |
| `GET /healthz/ready` | `200` once a configuration is in force, `503` before. |
| `GET /metrics` | Version of the sidecar and use of the pod in the text format of Prometheus; see the [metrics reference](metrics.md#sidecar-metrics). |
| `GET /status` | JSON with the sidecar version, readiness, configuration version, agent, mode, number of active runs, the last configuration error, the state of the budget leases and the reason of a lockdown. |

## Configuration bundle

The sidecar enforces a configuration bundle: the Agent and the AgentPolicies,
ModelProviders, ToolServers and IdentityProvider that apply to it, the endpoints of the agents it
may call, the referenced credentials and the IDs of stopped runs. It obtains the bundle from one of two sources:

- **Server** (`--server-url`): the sidecar long-polls the platform server and
  authenticates with the projected service account token in `--token-file`,
  which must be issued for the `kap-server` audience. The server's certificate
  is verified with the certificate authority in `--server-ca-file` or the
  `KAP_SERVER_CA` environment variable. When the server is unreachable, the
  last bundle stays in force and the sidecar reconnects with exponential
  backoff.
- **File** (`--bundle-file`): the bundle is read as JSON or YAML and reloaded
  whenever the file changes. This source suits development and environments
  without the server.

A bundle that fails to compile is rejected and the previous configuration stays
in force; the error is reported in `/status`.

```yaml
version: "42"
agent:
  metadata: {name: triage, namespace: team-a, labels: {tier: prod}}
  spec:
    mode: Service
    models: [{provider: openai, allow: ["gpt-5*"]}]
    tools: [{server: tickets}]
policies: []        # AgentPolicy objects
providers: []       # ModelProvider objects
toolServers: []     # ToolServer objects
identityProvider: null  # IdentityProvider object of spec.users
peers:              # granted agents that admit the agent
  - {namespace: team-b, name: researcher, url: "http://researcher.team-b.svc:8080"}
credentials:
  openai/api-key: "..."   # "<secret>/<key>" to value
stoppedRuns:
  run-1234: "stopped by operator"
```

## Flags

| Flag | Default | Description |
|---|---|---|
| `--server-url` | `$KAP_SERVER_URL` | Base URL of the platform server. |
| `--server-ca-file` | `$KAP_SERVER_CA_FILE` | Certificate authority of the server; defaults to the PEM in `$KAP_SERVER_CA`, then to the system roots. |
| `--token-file` | `/var/run/secrets/kap.dev/token` | Projected service account token for the server. |
| `--bundle-file` | `$KAP_BUNDLE_FILE` | Path of a configuration bundle, used instead of the server. |
| `--proxy-address` | `127.0.0.1:15000` | Address of the explicit proxy. |
| `--outbound-address` | `127.0.0.1:15001` | Outbound interception address; empty disables it. |
| `--inbound-address` | `:15006` | Inbound interception address; empty disables it. |
| `--admin-address` | `:15020` | Address of the admin endpoints. |
| `--send-events` | `true` | Send step events to the server, in addition to logging them. Applies only with `--server-url`. |
| `--detect-bypass` | `true` | Detect sockets of the sidecar's user that the sidecar does not own, deny every further request and report them to the server; see [traffic around the sidecar](injection.md#traffic-around-the-sidecar). Applies to the outbound interception mode when the sidecar does not run as root. |
| `--run-idle-timeout` | `15m` | End runs that have made no request for this long. Does not apply to the run of a task or scheduled pod. |
| `--log-level` | `info` | `debug`, `info`, `warn` or `error`. |
| `--version` | | Print the version and exit. |

The pod identity is read from the `POD_NAMESPACE`, `POD_NAME` and `POD_UID`
environment variables, and the HTTP requests of the pod's probes and lifecycle
hooks from `KAP_PROBES`, a JSON array of objects with `port` and `path`. Calls to
and from other agents require `--server-url`.

Step events are written to standard error as structured JSON log records with
the message `step`. With `--server-url`, they are also sent to the server's
`POST /v1/sidecar/events` endpoint in batches of up to 500 events, at least once
per second. Up to 10,000 events, or 32 MiB, are buffered while the server is unreachable.
When the buffer is almost full, the captured payloads of new events are left out; when it
is full, the oldest events are dropped, which `kap_sidecar_lost_steps_total`
[counts](metrics.md#sidecar-metrics). When the sidecar shuts down, it sends the remaining
events, and reports the final consumption of budgets. If the server is unavailable, it
tries for up to 25 seconds, so that the pod takes longer to terminate.

Agents, and the servers that they call, determine parts of an event, such as the name of a
tool. Names are recorded with up to 512 bytes, IDs with up to 256 and other text with up to
4 KiB. Longer text is cut, and ends with `~` and a part of its hash. Characters that the
database cannot store are replaced by U+FFFD.
