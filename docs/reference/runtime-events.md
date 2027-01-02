# Runtime events reference

On clusters that run [Tetragon](https://tetragon.io), the platform records what
agents do inside their containers: the programs they execute, the network
connections they open, and their access to credentials and system files. These
runtime events join the timelines of runs next to the model calls, tool calls
and egress connections that the sidecar governs. See
[ADR 0016](../adr/0016-runtime-events.md) for the design.

## Requirements

- Tetragon 1.0 or later with its JSON export enabled and pod association
  (the defaults of its Helm chart). The node agent reads
  `/var/log/tetragon/tetragon.log`, the export file of current Tetragon
  releases. If Tetragon writes another file, as older releases do with
  `/var/run/cilium/tetragon/tetragon.log`, change the `tetragon-export`
  volume and the `--export-file` flag of the `kap-node-agent` DaemonSet; the
  `export-filename` key of Tetragon's `tetragon-config` ConfigMap names the
  file.
- The platform's server connected to PostgreSQL, so that steps are recorded.

## Installation

Install Tetragon, then apply the `config/tetragon` kustomization after the
platform:

```sh
helm repo add cilium https://helm.cilium.io
helm install tetragon cilium/tetragon --namespace kube-system
kubectl apply --server-side -k "https://github.com/MinhQuang02/kube-agent-platform/config/tetragon?ref=main"
kubectl -n kap-node rollout status daemonset/kap-node-agent
```

Releases attach the same resources as `tetragon.yaml`. The kustomization
creates:

| Resource | Purpose |
|---|---|
| Namespace `kap-node` | Runs the node agent with the `privileged` Pod Security level, which its hostPath volume and root user require. |
| DaemonSet `kap-node-agent` | Reads Tetragon's export on every node and reports the events of governed pods to the server. |
| ServiceAccount `kap-node-agent` | The identity the server accepts runtime events from. |
| Role and RoleBinding `kap-node-agent` in `kap-system` | Read access to the `kap-server-ca` ConfigMap, which holds the server's certificate authority. |
| TracingPolicy `kap-agent-runtime` | Traces network connections and sensitive file accesses in pods labeled `kap.dev/agent`. |

The server accepts runtime events from the `kap-node/kap-node-agent` service
account by default. To install the node agent under another name, set the
server's `--node-agent-service-account` flag to its `namespace/name`; an empty
value disables runtime events.

## Recorded events

Runtime events are steps of three kinds. Their decision is always allowed:
they are observed, not authorized.

| Kind | Observed operation | Fields |
|---|---|---|
| `ProcessExec` | A program was executed in an agent container. | `process` |
| `NetworkConnect` | A TCP connection was initiated to `host` (an IP address) and `port`. Connections to the loopback interface, which are requests to the sidecar, are not recorded. | `host`, `port`, `process` |
| `FileAccess` | A credential file was read or written, or a file in a system directory was written. `operation` is `Read` or `Write`. | `path`, `operation`, `process` |

`process` describes the process that caused the event:

| Field | Description |
|---|---|
| `container` | Container of the process. Events of the platform's `kap-sidecar` and `kap-init` containers are not recorded. |
| `binary` | Path of the executable. |
| `arguments` | Command line arguments, up to 4 KiB. Recorded only for agents with `spec.observability.payloadCapture: Full`, because arguments can contain secrets, and [redacted](recorded-content.md#redaction). |
| `pid`, `uid` | Process and user ID in the container. |
| `cwd` | Working directory. |
| `parent` | Executable of the parent process. |

`FileAccess` events cover these paths:

| Paths | Operations |
|---|---|
| `/var/run/secrets/`, `/run/secrets/` (mounted Secrets and service account tokens), `/etc/shadow`, `/etc/gshadow`, `/etc/sudoers`, `/root/.ssh/` | Read and write |
| `/etc/`, `/usr/`, `/bin/`, `/sbin/`, `/lib/`, `/lib64/`, `/boot/` | Write |

Tetragon reports repeated identical file accesses of a process at most once a
minute. To trace other paths, apply a TracingPolicy with the same name and the
same kprobes; the node agent reports `tcp_connect` and
`security_file_permission` events of the policy named by its
`--tracing-policy` flag.

## Attribution to runs

The server attributes each event to the agent named by its pod's
`kap.dev/agent` label:

| Agent mode | Attribution |
|---|---|
| `Task`, `Scheduled` | The run of the pod: each pod executes exactly one run, whose ID is the pod UID. Runtime events appear in the run's timeline, and the run's summary counts them as `runtimeEvents`. |
| `Service` | The agent and the pod. A service pod handles many runs at once, so its runtime events cannot be assigned to one of them; they are listed as [steps](api.md#list-steps) of the agent and the pod, and appear in the agent's audit chain. |

Runtime events are counted apart from a run's governed requests. Run limits,
step counts, the `kap_steps_total` metric and SLOs measure governed requests
only.

```console
$ kubectl kap runs show 5d0c7d3e-91a8-4c51-9d26-0e1b3c7f2a11
Run:             5d0c7d3e-91a8-4c51-9d26-0e1b3c7f2a11
Agent:           team-a/builder (Task)
Status:          Ended
Started:         2026-12-19T10:00:00Z (60s ago)
Duration:        5.000s
Steps:           2 (1 model call, 0 tool calls, 1 egress connection)
Runtime events:  4
Denials:         1
Tokens:          912 input, 88 output
Cost:            $0.000198

TIME     KIND            TARGET                                               DECISION             DETAILS
+0.000s  ProcessExec     /usr/bin/python3 agent.py                            observed             container agent, pid 7, uid 1000, parent /bin/sh
+2.114s  ModelCall       openai/gpt-4.1-mini                                  allowed              912/88 tokens, $0.000198, HTTP 200, 1.204s
+3.320s  ProcessExec     /usr/bin/curl -sS https://pypi.org/simple/           observed             container agent, pid 31, uid 1000, parent /bin/sh
+3.322s  NetworkConnect  151.101.0.223:443                                    observed             by /usr/bin/curl, container agent, pid 31, uid 1000
+3.324s  Egress          pypi.org:443                                         denied (Capability)  egress to host "pypi.org" is not granted to the agent
+3.910s  FileAccess      /var/run/secrets/kubernetes.io/serviceaccount/token  observed             read, by /usr/bin/python3, container agent, pid 7, uid 1000
```

The runtime events of a service agent's pod, or of any agent, are listed with
`kubectl kap steps`:

```console
$ kubectl kap steps --agent support-assistant --pod support-assistant-6f7c9-2xkqp --since 10m
AGE   AGENT               KIND             TARGET                                   DECISION   RUN
12s   support-assistant   NetworkConnect   10.96.0.10:53                            observed   -
12s   support-assistant   ProcessExec      /usr/bin/nslookup api.example.com        observed   -
3m    support-assistant   ModelCall        openai/gpt-4.1-mini                      allowed    run-4b1e7c9a0d2f3e58
```

## Trust model

The server accepts a batch of runtime events only from a pod that runs as the
node agent's service account, authenticated with a projected token for the
`kap-server` audience. Every event must name a governed pod scheduled on the
caller's node, and its container ID must be one of the pod's containers, so a
node agent cannot report events of pods on other nodes or of an earlier pod
with the same name. Events that fail these checks are dropped and counted in
`kap_runtime_events_rejected_total`.

## Volume limits

The node agent reports at most `--events-per-pod` events per second per pod
(50 by default, with bursts of `--burst-per-pod`, 500), and queues at most
`--queue-size` events (10,000) for delivery. It sends batches of up to 500
events every second and retries while the server is unavailable. Events beyond
these limits are dropped and counted in `kap_node_agent_events_dropped_total`.

## Node agent

| Flag | Default | Description |
|---|---|---|
| `--export-file` | `/var/log/tetragon/tetragon.log` | Tetragon's JSON export file. The agent follows it across rotations. |
| `--from-start` | `false` | Read the export file from its beginning at startup rather than from its end. |
| `--tracing-policy` | `kap-agent-runtime` | TracingPolicy whose network and file access events are reported. |
| `--server-url` | `https://kap-server.kap-system.svc` | Base URL of the server. |
| `--ca-configmap` | `kap-system/kap-server-ca` | ConfigMap with the server's certificate authority in `ca.crt`. |
| `--server-ca-file` | | Certificate authority file, used instead of the ConfigMap. |
| `--token-file` | `/var/run/secrets/kap.dev/token` | Projected service account token for the server. |
| `--events-per-pod`, `--burst-per-pod` | `50`, `500` | Rate limit of reported events per pod. |
| `--queue-size` | `10000` | Events waiting for delivery at most. |
| `--metrics-bind-address` | `:9090` | Address of `/metrics` and `/healthz`; `0` disables them. |

Its metrics:

| Metric | Type | Labels | Description |
|---|---|---|---|
| `kap_node_agent_events_read_total` | Counter | | Runtime events of governed pods read from the export. |
| `kap_node_agent_events_sent_total` | Counter | | Runtime events delivered to the server. |
| `kap_node_agent_events_dropped_total` | Counter | `reason` | Events or lines dropped: `rate_limited`, `queue_full`, `rejected` by the server, `malformed`, `too_long`. |
| `kap_node_agent_send_failures_total` | Counter | | Failed attempts to deliver a batch. |

## Troubleshooting

- **No runtime events are recorded.** Check that the node agent runs on the
  node of the agent's pod and that its log shows no delivery errors
  (`kubectl -n kap-node logs daemonset/kap-node-agent`), that Tetragon writes
  `/var/log/tetragon/tetragon.log` on that node, and that
  `kubectl get tracingpolicy kap-agent-runtime` exists. `kap_node_agent_events_read_total`
  stays at zero if the export holds no events of governed pods.
- **Exec events are recorded but no connections or file accesses.** The
  TracingPolicy may have failed to load; Tetragon logs the reason.
- **Events are rejected.** `kap_runtime_events_rejected_total` on the server
  names the reason: `unknown_pod` and `unknown_agent` for pods or agents that
  no longer exist, `other_node` for pods on another node, `unknown_container`
  for containers the pod does not run.
