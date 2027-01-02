# Threat model

This page describes what Kube Agent Platform (KAP) protects, against whom, how,
and which risks remain. It covers the platform as installed from
`config/default`, with the optional Tetragon integration where noted.

## Assets

| Asset | Why it matters |
|---|---|
| Model provider and tool server credentials | Grant spending and access on behalf of the organization |
| Data reachable by agents: tools, hosts, Kubernetes resources | The target of exfiltration and of destructive actions |
| Budgets | Bound the cost of runaway or abused agents |
| Recorded runs, steps and the audit chain | The evidence of what agents did |
| Tokens of users, and the client secret that exchanges them | Give access to tool servers with the permissions of a person |
| The identity signing key | Tool servers trust the identity tokens it signs to authorize requests per agent |
| The platform's control: policies, quarantine, run stop | Must keep working while an agent misbehaves |
| Approvals of held tool calls | Authorize sensitive operations case by case, and record who authorized them |

## Trust boundaries

```mermaid
flowchart LR
    subgraph pod [Agent pod]
        agent[Agent containers<br/>untrusted]
        sidecar[kap-sidecar<br/>trusted]
    end
    users[Users<br/>Kubernetes RBAC] --> kube[(Kubernetes API)]
    kube --> controller[Controller]
    kube --> server[Server]
    sidecar <-- "projected token, TLS" --> server
    agent -- "all traffic" --> sidecar
    sidecar --> external[Providers, tools, hosts]
```

- **Agent containers are untrusted.** Their code may be buggy, manipulated by
  prompt injection through the data it reads, or written by an attacker.
- **The sidecar, the init container, the controller, the server and the node
  agent are trusted.** They run the platform's images, which the validating
  webhook pins.
- **Users are authorized by Kubernetes RBAC.** Platform resources, records and
  incident actions are Kubernetes resources and subresources; the web console
  acts with each user's own credential.
- **Cluster administrators, nodes and the container runtime are trusted.** An
  attacker with node or cluster-admin access is out of scope.

## Threats and mitigations

### A compromised or manipulated agent

| Threat | Mitigation |
|---|---|
| Calls a model, tool or host it was not granted | Capabilities deny by default; every request passes the sidecar, which authorizes it against the Agent's grants and the guardrail policies |
| Disguises a request so that the sidecar and the upstream server read it differently | Request bodies whose meaning depends on the JSON parser, with repeated names or names that differ only by case, are rejected |
| Reaches other endpoints of a tool server's host with the platform's credential | Paths with dot segments, encoded or not, are rejected, and requests with methods that MCP does not use as well |
| Turns a connection to a tool server or model provider into a tunnel | Requests to switch the protocol, such as to WebSocket or HTTP/2, are relayed without the switch, so every request passes the sidecar |
| Reaches the network around the sidecar over TCP | `kap-init` redirects all outbound TCP of the pod to the sidecar |
| Reaches the network over UDP, ICMP or TCP to other DNS servers | `kap-init` rejects every outbound packet that is not redirected, except DNS to the pod's nameservers |
| Sends raw frames with packet sockets | The injector drops `NET_RAW` from agent containers; the validating webhook rejects containers that keep it |
| Removes the redirection rules | The validating webhook rejects containers with `NET_ADMIN`, `SYS_ADMIN`, `BPF` or privileged mode, and pods on the host network |
| Runs as the sidecar's user, whose traffic is not redirected | The validating webhook rejects containers that declare the sidecar's user ID; see the residual risks for images that set it themselves |
| Inspects or signals the sidecar | The validating webhook rejects shared process namespaces, `SYS_PTRACE`, and ephemeral containers that target the sidecar |
| Steals provider or tool credentials | Agents never receive credentials: the sidecar adds them to forwarded requests. The token with which the sidecar authenticates to the server is mounted only into the sidecar, and the server answers only the pod's own sidecar |
| Impersonates another agent toward the server | The server identifies sidecars by their projected service account token and the pod it names, and sets the agent of every report from that identity |
| Impersonates another agent toward a tool server | Identity tokens are signed by the server, which sets their claims from the sidecar's verified identity and issues them only for tool servers granted to the agent; a token's audience is one tool server, and it expires after five minutes |
| Impersonates another agent toward an agent, or claims to act for a user | Calls to agents carry an identity token with the called agent as its audience, issued only if the caller is granted the agent and admitted by it; the sidecar of the called agent verifies it and passes the caller on in a header that it removes from every other request |
| Has another agent do what it may not do itself | The called agent's run records the caller and the depth of the delegation, which policies of the called agent can restrict; `spec.a2a` admits callers explicitly across namespaces |
| Acts for a user who did not ask it to | Tool servers with `spec.userToken` receive only tokens that the identity provider issued for the user of the run, which the sidecar takes from a verified inbound request; the token is available only while a request or task of that user is in progress |
| Reads the user's token, or obtains tokens of the identity provider itself | The sidecar removes the token from the request and keeps exchanged tokens and the client secret in its memory; `forwardToken` gives up this protection |
| Hides the chain of delegation, for example by naming a new run | The depth is taken from verified tokens; a request that cannot be attributed to a run gets the longest chain among the runs in progress |
| Approves its own held tool calls | Deciding requires `update` on `approvals/approval`, which the platform does not grant to agents' service accounts, and the server rejects decisions by the service account of the agent's pods |
| Reports good scores for its own runs | Scoring requires `create` on `runs/scores`, which the platform does not grant to agents' service accounts, and the server rejects scores by the service accounts of the agent's pods; every score records who gave it |
| Executes an approved call more than once, or with other arguments | An approval belongs to the call's agent, run, tool and canonical arguments, and allows one execution: the sidecar marks it used before forwarding the call |
| Floods reviewers with approval requests | Retries of a pending call join its approval, and a denial answers retries of the call until it expires; run limits bound the tool calls of a run |
| Uses its grants in ways it never did, for example after a prompt injection | Anomaly detection reports first uses of models, tools and hosts, and runs far above the agent's usual totals; it does not block them, so grants should stay narrow |
| Exhausts budgets or loops, alone or by agents that call each other | Chains of agent calls are limited to 8 unless declared otherwise; run limits on steps, tool calls, tokens, cost and duration; loop detection; budgets enforced with leases |
| Runs as the sidecar's user to evade redirection | The webhook rejects containers that declare the user; the sidecar detects sockets of its user outside itself, locks the pod down and has the agent quarantined |
| Keeps acting during an incident | Run stop, suspend and quarantine; quarantine adds a NetworkPolicy that isolates the pod independently of the sidecar |
| Executes unexpected programs or reads credential files | Recorded as runtime events with Tetragon, attributed to runs |
| Reads Kubernetes secrets with its service account | Reported in the agent's access graph with `BroadGrant` findings; reduce the service account's RBAC permissions or disable token mounting |

### Other actors

| Threat | Mitigation |
|---|---|
| A user reads records or changes agents beyond their permissions | Records are served through the Kubernetes aggregation layer with SubjectAccessReviews; audit export requires `get` on `agents/audit`; the console has no permissions of its own |
| A web page abuses a signed-in console user | Session cookies are `SameSite=Strict`; the console requires its own request header and rejects cross-site requests; a strict Content Security Policy applies |
| Recorded steps are altered or deleted in the database | Each agent's steps form a hash chain whose head is signed every five minutes with a key the database does not hold; verification detects changed, missing and reordered records |
| A sidecar reports false steps | Reports carry the verified agent and pod; a sidecar can report only for its own agent |
| A sidecar requests approvals with false rules or timeouts | The server resolves the rules, reviewers and timeout of an approval from the AgentPolicies it reads, and records the verified agent and pod |
| A policy author makes the server reach internal endpoints through an approval webhook | The server does not follow redirects and refuses connections to loopback, link-local and multicast addresses, including instance metadata services; notifications are POST requests with a fixed body, and responses are discarded |
| A receiver accepts forged notifications | Webhooks with a signing key get an HMAC-SHA256 signature over a timestamp and the body |
| A user without authority decides an approval | Decisions require `update` on `approvals/approval` in the namespace and membership in the reviewers of every matching rule that lists reviewers; the reviewer's identity is recorded with the decision and in the step |
| A tool server replays a token to another tool server | Tokens name one tool server as their audience, which verifiers check; the token that a user sent to the agent is never passed on |
| A client claims to be another user | The sidecar verifies the signature, issuer, audience and lifetime of users' tokens and removes the `X-Kap-User` header from every request it receives |
| A client continues the run of another user to act with that user's identity | A run belongs to the user of its first request; requests of others that name it are rejected |
| The identity signing key is stolen | The key is held in a Secret of the platform namespace that only the controller and the server read; deleting the Secret rotates it |
| The server is unavailable | Sidecars keep enforcing the last configuration; budget leases bound the spending that proceeds without the server |

## Residual risks

- **Delegation outside the platform.** Agents that reach each other as egress to
  a host name, instead of through `spec.agents`, are not recognized as agents:
  the called agent treats the caller like a user, and the chain starts anew. Set
  `spec.a2a.agentsOnly` on agents that only other agents should call, and do not
  allow their hosts in `spec.egress`. An agent that neither propagates the run ID
  nor answers with a task, and calls other agents after it answered, also starts
  a new chain.

- **Runs that a service agent names.** A service agent serves many requests in one
  pod and may name the run of a request it sends, so a compromised one can spread
  its work over many runs, each with the limits of a run. The limits of a task or
  scheduled agent cover its whole pod, and so do those of a service agent with
  `spec.concurrency.maxRunsPerPod: 1` while it serves a request. Set this limit, or an
  AgentBudget, which bounds the spending regardless of runs and also covers work outside
  of requests.

- **Users served at the same time.** A compromised agent chooses which run a call
  names, so it can use the identity of any user whose request it is serving at that
  moment, and pass the data of one user to another. The scopes that the identity
  provider grants the client bound the effect. With `spec.concurrency.maxRunsPerPod: 1`,
  an agent can only act for the user it serves. It may still keep data of earlier requests
  in memory, so run agents that handle sensitive data per user group if this matters.
- **Identity providers without TLS.** The API accepts `http` URLs for providers inside
  the cluster. Whoever controls the network path can then replace the provider's keys.
  Use `https` URLs.

- **DNS as a channel.** Pods resolve names through the cluster's resolvers,
  which forward queries to upstream servers. A compromised agent can encode
  data in the names it resolves. Restrict upstream resolution in the cluster's
  DNS configuration if this matters.
- **Allowed hosts as channels.** Egress is authorized by host name without TLS
  interception. Anything an agent may send to an allowed host, model provider
  or tool server can carry data; grant hosts that accept arbitrary content,
  such as paste or storage services, with care. Hosts behind a shared content
  delivery network may accept requests for other domains inside a TLS session
  whose server name is allowed.
- **Containers that run as the sidecar's user.** Redirection exempts the
  sidecar's user ID, `15337`. An image whose `USER` is `15337` and that is
  deployed without a `runAsUser` in the pod spec, or a root container that
  changes its user at runtime, bypasses the redirection. The sidecar detects
  the sockets of such a container within seconds, denies every further request
  of the pod and has the agent quarantined, but traffic sent before detection
  is not governed, and a container that sends only short-lived UDP datagrams
  between two scans may not be detected. Use images that run as another user,
  set `runAsUser` on agent containers, and run agent containers as non-root.
- **Excluded destinations.** Destinations excluded with
  `--sidecar-exclude-outbound-ports` and `--sidecar-exclude-outbound-cidrs` are
  not governed.
- **Unrestricted pod security.** `kap-init` needs `NET_ADMIN`, so namespaces of
  governed pods cannot enforce the `baseline` Pod Security Standard. Admission
  policies other than the platform's should still restrict agent containers.
- **Recorded payloads.** With `payloadCapture: Full`, everyone who may list the steps of
  a namespace, which the `view` role includes, can read the prompts, answers and arguments
  of its agents. Redaction removes credentials in known formats and configured patterns. It
  is not a guarantee that no secret or personal data is recorded. Capture payloads only
  for agents that need it, and bind `view` to users who may see what their agents process.
- **Arguments of held calls.** Approvals record the arguments of the calls
  they hold, up to 64 KiB, regardless of the agent's payload capture mode and without
  redaction, and
  users who may list approvals can read them. Grant `approvals` to users who
  may see the data agents pass to the tools that require approval.
- **Users in records.** Runs, steps, approvals and traces of agents with
  `spec.users` name the user they acted for, so everyone who may read them learns who
  used an agent and what for. Restrict access to them, and choose a claim for
  `spec.claims.username` of the IdentityProvider, or none, accordingly.
- **Notification receivers.** Notifications carry the agent, user, tool, rules and
  decision of an approval, and its arguments for webhooks that include them,
  to systems outside the cluster. Webhooks can reach services in private
  address ranges, including services of the cluster; restrict the server's
  egress with a NetworkPolicy if that matters.
- **Reviewer judgment.** An approval authorizes the call that a reviewer saw,
  not the effects of the tool. Reviewers should know what the tool does with
  the arguments they approve.
- **Ungoverned workloads.** Only pods of Agents are governed. Pods that run
  agents without an Agent resource are not.
- **Sandbox escape.** Containers share the node's kernel unless the Agent uses a
  sandboxed runtime class such as gVisor or Kata Containers. The sidecar runs in
  the same sandbox as the agent, and Tetragon does not see what processes do
  inside it; see
  [Sandboxed runtimes](../reference/injection.md#sandboxed-runtimes).

## Reporting vulnerabilities

Report vulnerabilities privately as described in [SECURITY.md](../../SECURITY.md).
