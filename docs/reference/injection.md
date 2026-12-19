# Sidecar injection reference

The controller's admission webhooks add the data plane to the pods of agents
and reject pods that could bypass it. This page describes which pods are
governed, what is added to them, and the requirements they must meet.

## Governed pods

| Pod | How it is selected | Namespace requirement |
|---|---|---|
| Pods of managed agents | The `kap.dev/agent` label, which the controller sets on the Deployments, Jobs and CronJobs it creates | None |
| Pods of attached agents | The agent's `spec.workload.selector` | The namespace is labeled `kap.dev/injection: enabled` |

The webhooks never act on pods in `kube-system` and in the platform's own
namespace. A pod that matches the selectors of several attached agents is
rejected. A pod labeled `kap.dev/agent` for an agent that does not exist is
rejected.

Injection fails closed: while the webhooks are unavailable, governed pods are
not created. Pods in namespaces without the label, and pods that no agent
selects, are never affected.

To enable injection for attached agents in a namespace:

```sh
kubectl label namespace team-a kap.dev/injection=enabled
```

## What is added

### Containers

| Container | Kind | Purpose |
|---|---|---|
| `kap-init` | Init container, first | Installs the iptables rules that redirect the pod's TCP traffic to the sidecar. Runs as root with the `NET_ADMIN` and `NET_RAW` capabilities only. |
| `kap-sidecar` | Native sidecar (`restartPolicy: Always`), second | The data plane. Runs as user `15337` with a read-only root filesystem and no capabilities. |

Both run before any init container of the pod, so the traffic of the pod's own
init containers is governed too. The agent containers start once the sidecar
has received its configuration, which its startup probe reports.

Containers and volumes that use the reserved names `kap-init`, `kap-sidecar`,
`kap-token` and `kap-xtables` are replaced.

### Environment

Every other container receives these variables unless it defines them itself:

| Variable | Value |
|---|---|
| `KAP_AGENT` | The agent's name |
| `KAP_PROXY_URL` | `http://127.0.0.1:15000` |
| `OPENAI_BASE_URL`, `OPENAI_API_KEY` | The proxy endpoint of the first `OpenAI` provider in `spec.models`, and a placeholder key |
| `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` | The proxy endpoint of the first `Anthropic` provider in `spec.models`, and a placeholder key |
| `KAP_LLM_<PROVIDER>_URL` | The proxy endpoint of each granted ModelProvider |
| `KAP_MCP_<SERVER>_URL` | The proxy endpoint of each granted ToolServer |

Provider and server names are upper-cased and characters other than letters and
digits are replaced with underscores, so the ToolServer `jira-cloud` is reached
at `$KAP_MCP_JIRA_CLOUD_URL`. The placeholder API keys satisfy SDKs that require
a key; the sidecar replaces any key sent by the agent with the provider's
credential.

### Volumes and metadata

- `kap-token`: a projected service account token for the `kap-server` audience,
  mounted only into the sidecar, with which it authenticates to the server.
- `kap-xtables`: a memory-backed volume for the iptables lock of `kap-init`.
- The label `kap.dev/agent` (added for attached agents) and the annotation
  `kap.dev/sidecar: injected`.

## Traffic redirection

`kap-init` redirects:

- every outbound TCP connection to the sidecar's outbound listener, except
  connections of the sidecar's user, connections on the loopback interface,
  and destinations excluded cluster-wide;
- every inbound TCP connection to the sidecar's inbound listener, except
  connections to the sidecar's admin port `15020` and ports listed in the pod
  annotation `kap.dev/exclude-inbound-ports`.

Outbound connections to port 53 bypass the sidecar by default, so DNS over TCP
keeps working. Cluster administrators change the cluster-wide exclusions with
the controller flags `--sidecar-exclude-outbound-ports` and
`--sidecar-exclude-outbound-cidrs`. Excluded destinations are not governed; use
them only for infrastructure such as DNS or node-local services.

`kap-init` uses the nftables backend of iptables when the kernel supports it
and falls back to the legacy backend. IPv6 rules are installed alongside IPv4
rules; failing to install them is an error only if the pod has a routable IPv6
address.

## Pod requirements

The validating webhook rejects governed pods, and ephemeral containers added to
them, if:

- the pod uses the host network or host PID namespace, or shares a process
  namespace between its containers;
- a container other than the platform's runs as user `15337`, is privileged,
  adds the `ALL`, `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN`, `SYS_PTRACE` or `BPF`
  capability, or mounts `kap-token` or `kap-xtables`;
- `kap-sidecar` or `kap-init` is missing, uses another image or command, or the
  sidecar does not run as user `15337`;
- an ephemeral container targets `kap-sidecar`.

Agent images that run as user `15337` without declaring it in the pod spec
would bypass redirection and must not be used.

## Pod Security Standards

`kap-init` needs the `NET_ADMIN` and `NET_RAW` capabilities and runs as root,
which the `baseline` and `restricted` Pod Security Standards do not allow.
Namespaces of governed pods must therefore enforce at most the `privileged`
level. The agent containers themselves can and should follow the `restricted`
profile, which the validating webhook does not interfere with.
