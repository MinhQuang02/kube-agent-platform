# Performance

Every model call, tool call and egress connection of a governed agent passes
through its sidecar. This page reports the latency the sidecar adds and the
resources it uses, how the control plane copes with large fleets and with failures,
and how to reproduce the measurements.

## Overhead of the sidecar

Measured with `TestSidecarOverhead` on single-node kind clusters (Kubernetes
1.37): a workstation with 16 CPUs, and a GitHub-hosted runner with 4 CPUs
that the `Performance` workflow uses. A load generator sends chat completion
requests to a mock model server that answers immediately, once from a pod
without a sidecar and once from a governed task agent through its sidecar; the
difference is the sidecar's overhead.

Latency is measured with one request at a time, as an agent waits for each
model response: 2,000 requests after 200 warm-up requests, unary and streamed.

| Request | Metric | Overhead, workstation | Overhead, CI runner |
|---|---|---|---|
| Unary | Latency p50 | 0.28 ms | 0.31 ms |
| Unary | Latency p99 | 0.63 ms | 1.30 ms |
| Streamed | Latency p50 | 0.37 ms | 0.50 ms |
| Streamed | Latency p99 | 0.91 ms | 1.78 ms |
| Streamed | Time to first event p50 | 0.34 ms | 0.38 ms |
| Streamed | Time to first event p99 | 0.77 ms | 1.31 ms |

Throughput is measured with 8 concurrent unary requests, which saturate the
node's CPUs, shared by the load generator, the mock server and the sidecar:

| Metric | Workstation | CI runner |
|---|---|---|
| Requests per second, direct | 23,985 | 26,084 |
| Requests per second, through the sidecar | 6,733 | 2,615 |
| Latency p99 through the sidecar | 2.79 ms | 8.25 ms |

| Resource | Workstation | CI runner |
|---|---|---|
| Sidecar working set, idle | 7.3 MiB | 6.4 MiB |
| Sidecar working set, peak under load | 7.5 MiB | 6.4 MiB |
| Sidecar memory request and limit | 32 MiB, 256 MiB | |

The overhead includes the iptables redirection, the additional HTTP hop,
authorization against the agent's grants and guardrails, run attribution and
limits, usage accounting from the response, credential injection and the step
event. Most of it is the additional hop; authorization and accounting take a
few percent of the sidecar's CPU time. Streamed responses are relayed as they
arrive, so the sidecar adds to the time to the first token only, not to the
time between tokens.

Model calls typically take hundreds of milliseconds to seconds, so the sidecar
adds well under one percent to their latency. A single agent sends far fewer
requests than the throughput above.

## Start of tasks

A task waits until its pod has started: scheduling, the init container, the sidecar, and
loading the agent's framework. A [warm pool](concepts.md#warm-pools) does this before the
task exists. Measured on the workstation with the `openai-agents` example, whose image was
already on the node, from the creation of the AgentTask to the agent's first model call,
five tasks each:

| Agent | First model call after |
|---|---|
| New pod for each task | 4.3 to 5.3 s |
| Warm pool | 0.34 to 0.43 s |

The difference is larger when the node has to pull the image, when nodes have to be added,
and with a sandboxed runtime such as gVisor.

## Size of the fleet

Measured with `TestFleet`, which runs the controller and two replicas of the server as
processes, with a Kubernetes API server and a PostgreSQL database, on one workstation with 20
logical CPUs. The sidecars of the agents are simulated by the code that real sidecars use to
reach the server. Each of 1,000 agents makes one model or tool call per second, which is far
more than agents that wait for a model make.

| Situation | Measurement | Result |
|---|---|---|
| 1,000 agents are created | All have a workload after | 5.2 s |
| All sidecars connect at once | All have their configuration after | 10.4 s |
| All agents are changed at once | All sidecars have the change after | 2.9 s |
| One agent is changed, under load | Its sidecar has the change after, p50 and p99 | 9 ms, 38 ms |
| 1,100 steps per second | A step is recorded after, p50 and p99 | 0.71 s, 0.91 s |

Steps are recorded in batches, so the delay mostly consists of the time for which a sidecar
collects them. It does not delay the agent.

| Component | CPUs at 1,100 steps per second | Memory, peak |
|---|---|---|
| Controller | 0.01 | 107 MiB |
| Server, each of two replicas | 0.52 | 178 MiB |
| Server, a single replica | 0.95 | 240 MiB |

The database grows by about 1.3 KiB per step, including its indexes and the audit chain.

### Sizing

- **Up to 1,000 agents** work with the defaults of the chart: one controller, two servers, and a
  memory limit of 256 MiB each.
- **Servers** need CPU in proportion to the steps per second, about one CPU for 1,000 of them,
  and memory in proportion to the connected sidecars. One replica can serve 1,000 sidecars
  with the default memory limit, but not many more: raise `server.resources.limits.memory`
  for larger fleets, so that the remaining replicas can take over the sidecars of one that is
  down. Add replicas to share both.
- **The controller** needs CPU only while agents change. `--max-concurrent-reconciles`, set with
  `controller.extraArgs`, bounds the agents it works on at a time, and with them its
  requests to the Kubernetes API.
- **The database** needs storage for `server.retention`: an agent that makes 1,000 calls a
  day takes about 40 MiB with the default of 30 days, without recorded payloads.

## Failures

`TestFailures` interrupts parts of the platform while 100 agents work and are changed, one per
second. Agents do not wait for the control plane: their sidecars decide with the last
configuration, spend the part of each budget that was reserved for them, and keep steps until
they can be recorded.

| Failure | A change reaches its sidecar after, p50 and maximum | All steps are recorded after |
|---|---|---|
| The controller is down for 15 s | 8 ms, 12 ms | 1.1 s |
| A server is replaced | 11 ms, 92 ms | 0.7 s |
| A server crashes | 11 ms, 4.0 s | 0.7 s |
| The node of a server is lost | 12 ms, 23.5 s | 0.7 s |
| All servers are down for 45 s | 28.5 s, 53.8 s | 9.4 s |
| The database is down for 45 s | 10 ms, 26 ms | 7.2 s |
| The node of the database is lost for 45 s | 8 ms, 24 ms | 1.7 s |

The second column includes the outage, and the third is the time after the end of it. In all of
these cases:

- No call was denied because a budget could not be checked.
- Each of 35,863 steps was recorded exactly once, with the usage of each run and budget, and all
  audit chains could be verified.
- Agents that exhausted a shared budget of $8 spent $8.03. The cost of a call is known only
  after it was made, so each agent can exceed its part of a budget by one call.

Three things limit how long the servers may be down. A sidecar that used up its part of an
enforced budget denies model calls until it reaches a server. It keeps at most 10,000 steps.
And it does not learn about changes, such as a stopped run; a quarantine still takes effect
through its NetworkPolicy, which needs only the controller.

## Objectives

| Objective | Target | Workstation | CI runner |
|---|---|---|---|
| Added latency, p99 | at most 5 ms | 0.63 ms | 1.30 ms |
| Added time to first token, p99 | at most 10 ms | 0.77 ms | 1.31 ms |
| Sidecar working set, idle | at most 64 MiB | 7.3 MiB | 6.4 MiB |

The test fails when a request fails or when the idle sidecar's working set
exceeds 64 MiB. The tests of the control plane fail when a step is lost or recorded
twice, when an audit chain cannot be verified, when a change does not reach its
sidecar, and when a budget is exceeded.

## Reproducing

Against a cluster with the platform installed and the end-to-end images
loaded, as in the [contributing guide](../CONTRIBUTING.md):

```sh
make test-perf
```

Set `KAP_E2E_PERF_REPORT` to a file path to write the results in Markdown.
`BenchmarkModelCall` in `internal/dataplane/proxy` measures the model proxy
alone, with a CPU profile if requested:

```sh
go test ./internal/dataplane/proxy -run '^$' -bench BenchmarkModelCall -cpuprofile cpu.prof
```

The tests of the control plane need no cluster, only an empty PostgreSQL database:

```sh
export KAP_TEST_DATABASE_URL='postgres://kap:kap@127.0.0.1:5432/kap?sslmode=disable'
KAP_LOAD_AGENTS=1000 make test-load
```

| Variable | Default | Description |
|---|---|---|
| `KAP_LOAD_AGENTS` | 200; 100 for `TestFailures` | Agents, each with one pod |
| `KAP_LOAD_REPLICAS` | `2` | Replicas of the server in `TestFleet` |
| `KAP_LOAD_RATE` | `1` | Calls per second of each agent |
| `KAP_LOAD_DURATION` | `1m` | How long `TestFleet` measures constant load |
| `KAP_LOAD_REPORT` | | File to append the results to, in Markdown |
| `KAP_LOAD_LOGS` | | Directory for the logs of the controller and the servers |

The `Performance` workflow runs all tests weekly and on demand on a
GitHub-hosted runner and publishes the results in the run's summary; absolute
numbers there vary with the runner.

The measurement of the overhead relies on:

- `test/e2e/loadgen`, the load generator, which reports latency percentiles
  and, for streamed requests, the time to the first server-sent event, for
  sequential requests and for concurrent requests;
- the kubelet's summary API, sampled every two seconds, for the sidecar's
  working set: before the load starts for the idle value, and throughout for
  the peak.
