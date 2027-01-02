# Web console reference

The web console (`kap-console`) is a browser interface to the platform: the
fleet, runs and their timelines, steps, access graphs, policies, budgets and
audit chains, with the incident actions of the `kubectl kap` plugin. It is
installed with the platform as the `kap-console` Deployment and Service in the
`kap-system` namespace.

## Pages

| Page | Content |
|---|---|
| Fleet | What needs attention: tool calls that await approval, revisions that await promotion, anomalies of the last 24 hours, and agents that are quarantined or not ready. Every agent with its owner, mode, pods, state and activity over the last 24 hours, with totals and their course for the namespace or the cluster. |
| Activity | Cost, runs, tokens and denied requests per hour over 24 hours, or per day over 7 or 30 days in the time zone of the browser. Without a selected namespace, the cost is divided by namespace: the four with the highest cost and the others together. The agents with the highest cost in the period. |
| Agent | Activity over 24 hours and 7 days, and its course over up to 30 days; the declaration, capabilities, run limits, SLOs and conditions; the agent's runs and steps; its access graph and findings; its pods and Kubernetes events. For agents with a rollout, its progress and gates, the settings that the new revision changes, and the history of revisions with their runs. Actions: scale, suspend, resume, quarantine, release; promote, reject and retry a revision. |
| Runs | Recorded runs, most recently started first, filtered by agent, user and time. |
| Run | The user the run acted for, the revision that executed it, its evaluation scores, the run's totals and its timeline: every step with its offset, target, decision and duration, and the recorded data of each step. For runs with calls between agents, the tree of runs that the calls connect, across agents and namespaces, with their status and cost. Action: stop the run. |
| Steps | Steps across runs, agents and pods, filtered by kind, run, pod, time and decision. |
| Approvals | Tool calls held for approval with their run and its user, rules and arguments, one row for each argument; decided approvals with the reviewer and reason. Characters that are otherwise invisible, such as bidirectional overrides and zero-width spaces, are shown as escape sequences. The navigation shows the number of pending approvals. Actions: approve, deny. |
| Anomalies | Behavior that deviates from the agents' recent history, filtered by agent, type and time. The pages of agents and runs show their own anomalies. |
| Access | The access of every agent with its findings, and reverse queries: the agents that can reach a host, a model, a model provider, a tool, a tool server, an agent or a secret, or that were observed to use a host, a model, a tool or an agent. |
| Policies | Guardrail policies with their rules, the agents they select and the recent steps their rules matched. |
| Simulate a policy | The effect that a new policy or a change of an existing one would have had on the requests of the last 24 hours, 7 days or 30 days: the requests it would have denied, held for approval or allowed, by rule and agent, with the latest of them. The manifest is edited in the page and not applied to the cluster. See [Testing a policy](policy.md#testing-a-policy). |
| Budgets | Budgets with their consumption in the current period against their limits, what happens near and at the limit, and whether models are being replaced. |
| Audit | Verification of an agent's audit chain against the published checkpoint keys, and export of the chain as JSON. |

The namespace selector at the top restricts every page to a namespace. Users
who may not list namespaces type the namespace they work in.

The search at the top, which Ctrl+K or ⌘K opens from every page, finds agents by their name,
namespace, owner or description, pages by their name, and the steps of a run by its ID.

The filters of a list are part of the address of the page, so a bookmark or a link that is
shared keeps them; the selected namespace is not. Lists of runs, steps, approvals and
anomalies show the 200 most recent records, and more on request.

The values of a chart are shown when the pointer is over a column, or with the arrow keys
when the chart has the focus; the button next to its title shows all of them as a table. The
last column, which is lighter, is the current hour or day and still grows.

The console follows the light or dark theme of the operating system. The
account menu selects a theme for the browser. Below a width of 1024 pixels, the
navigation moves to a menu.

## Access

The Service is of type `ClusterIP`. To open the console from a workstation,
forward a local port:

```sh
kubectl -n kap-system port-forward service/kap-console 8080:80
```

and open `http://localhost:8080`. To expose it to other users, put an Ingress
or Gateway with TLS in front of the Service. Session cookies are marked
`Secure`: browsers send them to `http://localhost` and over HTTPS only.

## Authentication

The console does not hold permissions of its own on the resources it shows.
Every request it forwards to the Kubernetes API server carries the signed-in
user's credential, so users see and change exactly what their RBAC permissions
allow, and the API server's audit log records them, not the console. The
`--auth` flag selects how users authenticate.

### Token (default)

Users sign in with a bearer token that the API server accepts, such as an OIDC
ID token or a service account token:

```sh
kubectl create token <service account> -n <namespace> --duration 8h
```

The console checks the token with a `SelfSubjectReview` and keeps it in a
session cookie that is encrypted and authenticated with AES-256-GCM, `HttpOnly`
and `SameSite=Strict`. Sessions last `--session-ttl` (8 hours by default) or
until the user signs out. A session ends earlier when the API server rejects
its token, for example because the token expired, and the user is asked to
sign in again.

The session key is the `kap-console-session` Secret of the platform namespace.
The controller creates it, and all console replicas share it. Deleting the
Secret and restarting the console rotates the key and ends every session.

### Authenticating proxy

With `--auth=header`, the console expects an authenticating reverse proxy, such
as oauth2-proxy, to send each request with an `Authorization: Bearer` header
carrying a token that the API server accepts. The console then shows no sign-in
page. Only the proxy may reach the console in this mode: restrict the Service
with a NetworkPolicy.

## Permissions

The pages need these permissions, all granted by the built-in `view` role of a
namespace except where noted:

| Page | Permissions |
|---|---|
| Fleet, Agent | `get`, `list` on `agentsummaries.records.kap.dev`; `get` on `agents.kap.dev` |
| Activity | `list` on `activityintervals.records.kap.dev` and `agentsummaries.records.kap.dev` |
| Runs, Run, Steps | `list`, `get` on `runs.records.kap.dev` and `steps.records.kap.dev`, or on `agents/runs` and `agents/steps` |
| Access | `get`, `list` on `agentaccesses.records.kap.dev`: the `edit` and `admin` roles |
| Policies, Budgets | `get`, `list` on `agentpolicies.kap.dev` and `agentbudgets.kap.dev` |
| Simulate a policy | `create` on `policysimulations.records.kap.dev` and `list` on `steps.records.kap.dev` in the namespace |
| Pods and events | `list` on `pods` and `events` |
| Audit | `get` on `agents/audit` in `records.kap.dev`: the `edit` and `admin` roles |
| Agent and run actions | `patch` on `agents.kap.dev`: the `edit` and `admin` roles |
| Anomalies | `list` on `anomalies.records.kap.dev` |
| Approvals | `list` on `approvals.records.kap.dev`; to decide, `update` on `approvals/approval`: the `admin` role and the `kap-approval-reviewer` ClusterRole |
| Namespace selector | `list` on `namespaces`, optional |

Actions that the user may not take are not shown; the console asks the API
server with a `SelfSubjectAccessReview`.

## Security

- The console forwards only the requests its pages make: reads of namespaces,
  pods, events and the `kap.dev` and `records.kap.dev` APIs, merge patches of
  Agents, decisions of approvals, simulations of policies, which change nothing, and
  `SelfSubjectAccessReview`s. Watches,
  other resources and other methods are rejected. Impersonation headers and cookies are removed from
  forwarded requests.
- Requests to the console's API must carry the `X-KAP-Console` header, which
  browsers do not send across sites without a CORS preflight that the console
  never grants, and cross-site requests identified by `Sec-Fetch-Site` are
  rejected.
- Pages are served with a Content Security Policy that allows scripts from the
  console only, and may not be framed.
- To verify audit chains, the console reads the chain with the user's
  credential and the public keys of the `kap-audit-public-keys` ConfigMap with
  its own service account, which may read nothing else.

## Flags

| Flag | Default | Description |
|---|---|---|
| `--bind-address` | `:8080` | Address the console listens on. |
| `--tls-cert-file`, `--tls-key-file` | | Certificate and key to serve HTTPS with; the console serves HTTP without them. |
| `--auth` | `token` | `token` to sign in with a bearer token, `header` to take it from an authenticating proxy. |
| `--session-key-file` | | File of 32 random bytes that encrypt session cookies. The manifest mounts the `kap-console-session` Secret. Without it, a key is generated at startup and sessions end when the console restarts. |
| `--session-ttl` | `8h` | How long a sign-in lasts. |
| `--insecure-cookies` | `false` | Allow session cookies over plain HTTP to hosts other than `localhost`. |
| `--kubeconfig` | | Kubeconfig of the cluster, for running outside it. Its server receives users' requests; its credentials are used for the console's own. |
| `--audit-keys-configmap` | `kap-system/kap-audit-public-keys` | ConfigMap, as `namespace/name`, that publishes the audit public keys. |
| `--max-audit-records` | `200000` | Longest audit chain the console verifies; longer chains are verified with `kubectl kap audit verify`. |
| `--log-level` | `info` | `debug`, `info`, `warn` or `error`. |

## Development

The single-page application lives in `web/` and is embedded into the console
binary at build time. See [CONTRIBUTING.md](../../CONTRIBUTING.md#web-console)
for the development workflow.
