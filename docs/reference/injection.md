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
| `KAP_TASK_URL` | For `Task` agents, the address at which the agent [reads its task](sidecar.md#reading-the-task) |
| `OPENAI_BASE_URL`, `OPENAI_API_KEY` | The proxy endpoint of the first `OpenAI` provider in `spec.models`, and a placeholder key |
| `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` | The proxy endpoint of the first `Anthropic` provider in `spec.models`, and a placeholder key |
| `KAP_LLM_<PROVIDER>_URL` | The proxy endpoint of each granted ModelProvider |
| `KAP_MCP_<SERVER>_URL` | The proxy endpoint of each granted ToolServer |
| `KAP_A2A_<AGENT>_URL` | The proxy endpoint of each granted agent, which is the base URL for A2A clients |

Provider, server and agent names are upper-cased and characters other than letters and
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
  DNS connections to the pod's nameservers, and destinations excluded
  cluster-wide;
- every inbound TCP connection to the sidecar's inbound listener, except
  connections to the sidecar's admin port `15020` and ports listed in the pod
  annotation `kap.dev/exclude-inbound-ports`.

It also rejects every other outbound packet of the pod's containers, so that
nothing leaves the pod around the sidecar:

| Outbound traffic of the pod's containers | Result |
|---|---|
| TCP connections | Redirected to the sidecar, which authorizes them as egress |
| DNS over UDP and TCP to the nameservers of the pod's `/etc/resolv.conf` | Allowed |
| Replies to inbound connections | Allowed |
| Destinations excluded cluster-wide | Allowed |
| Other UDP, such as DNS to other servers or QUIC | Rejected |
| ICMP, such as `ping` | Rejected |

The nameservers are the cluster DNS service, or the node-local DNS cache, for
pods with the default `ClusterFirst` DNS policy. DNS queries remain a channel
to the cluster's resolvers; see the [threat model](../security/threat-model.md).

Cluster administrators exclude destinations with the controller flags
`--sidecar-exclude-outbound-ports`, for TCP ports, and
`--sidecar-exclude-outbound-cidrs`, for networks. Excluded destinations are not
governed; use them only for infrastructure such as node-local services.

`kap-init` uses the nftables backend of iptables when the kernel supports it
and falls back to the legacy backend. IPv6 rules are installed alongside IPv4
rules; failing to install them is an error only if the pod has a routable IPv6
address.

The injected pod drops the `NET_RAW` capability, which container runtimes
grant by default, from every container that does not drop it already: raw and
packet sockets would send frames that the redirection rules do not see.

## Pod requirements

The validating webhook rejects governed pods, and ephemeral containers added to
them, if:

- the pod uses the host network or host PID namespace, or shares a process
  namespace between its containers;
- a container other than the platform's runs as user `15337`, is privileged,
  adds the `ALL`, `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN`, `SYS_PTRACE` or `BPF`
  capability, does not drop `NET_RAW`, or mounts `kap-token` or `kap-xtables`;
- `kap-sidecar` or `kap-init` is missing, uses another image or command, or the
  sidecar does not run as user `15337`;
- an ephemeral container targets `kap-sidecar`.

Ephemeral containers must drop `NET_RAW` too: debug governed pods with
`kubectl debug --profile=restricted`.

Agent images that run as user `15337` without declaring it in the pod spec
would bypass redirection and must not be used; the sidecar detects them at
runtime, as described below.

## Traffic around the sidecar

The redirection rules exempt the sidecar's user, so a container that runs as
user `15337` reaches the network without passing the sidecar. The validating
webhook rejects containers that declare this user, but cannot see an image
whose `USER` is `15337`, or a root container that changes its user at runtime.

The sidecar therefore scans the pod's sockets every two seconds: the socket
tables of the pod's network namespace, which list each socket's owner, against
the sockets among its own file descriptors. A socket of the sidecar's user
that the sidecar does not own, and that is still open on the next scan, means
another container runs as that user. The sidecar then:

1. denies every further model call, tool call and egress connection of the pod
   until it restarts, reporting the lockdown in its `/status` endpoint;
2. reports the sockets to the server, which records a `BypassDetected` warning
   event on the Agent, increments `kap_bypass_detections_total` and
   quarantines the agent. The quarantine adds a NetworkPolicy that isolates
   the agent's pods whatever user their containers run as, and lasts until an
   operator releases it.

Run the server with `--quarantine-on-bypass=false` to record the event without
quarantining. Detection is unavailable in sandboxes that do not provide the
socket tables; the sidecar then logs a warning at startup.

## Sandboxed runtimes

With `spec.runtime.runtimeClassName`, the pods of an agent run in a sandbox that keeps
agent containers away from the node's kernel. The sidecar and `kap-init` run in the
same sandbox as the agent, so the runtime must support the redirection rules.

**gVisor** is covered by the end-to-end tests. It must run with raw sockets enabled,
which its iptables support depends on:

```toml
# /etc/containerd/runsc.toml on the nodes
[runsc_config]
  net-raw = "true"
```

The setting does not give agent containers raw sockets, because injection drops their
`NET_RAW` capability. Without it, `kap-init` fails with `unable to initialize table
'nat'`, and the pod does not start.

**Kata Containers** is covered by the end-to-end tests, with release 4.5 and Cloud
Hypervisor (the RuntimeClass `kata-clh-runtime-rs`). It needs no configuration for the
platform, because the kernel of its guests has the iptables features that `kap-init`
uses. QEMU, the default hypervisor of Kata, boots the same kernel. Each pod is a virtual
machine, whose overhead the RuntimeClass adds to the requests of the pod.

The guest shares its network with the agent, so connections of the guest's own services
pass through the sidecar too, and count as the agent's. In release 4.5, the time service
of the guest image contacts `*.ntp.ubuntu.com` on nodes that offer a PTP clock. The
sidecar denies these connections, and they appear as denied egress in the agent's runs,
metrics and anomalies. To avoid that, turn the service off in the configuration of Kata:

```toml
# /opt/kata/share/defaults/kata-containers/runtime-rs/runtimes/clh-runtime-rs/config.d/50-time.toml
[hypervisor.clh]
kernel_params = "systemd.mask=chrony.service"
```

The guest then takes the time of the node when it starts and is not corrected afterwards.
For agents that run for weeks, use a guest image whose time service only reads the PTP
clock instead.

Tetragon observes the node's kernel and therefore not what processes do inside a
sandbox, so agents in gVisor or Kata have no [runtime events](runtime-events.md).

Other runtimes are not tested. Their kernel needs the iptables targets `REDIRECT` and
`REJECT` and the matches `owner` and `conntrack`.

## Pod Security Standards

`kap-init` needs the `NET_ADMIN` and `NET_RAW` capabilities and runs as root,
which the `baseline` and `restricted` Pod Security Standards do not allow.
Namespaces of governed pods must therefore enforce at most the `privileged`
level. The agent containers themselves can and should follow the `restricted`
profile, which the validating webhook does not interfere with.
