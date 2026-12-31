# Performance

Every model call, tool call and egress connection of a governed agent passes
through its sidecar. This page reports the latency the sidecar adds and the
resources it uses, and how to reproduce the measurements.

## Results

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

## Objectives

| Objective | Target | Workstation | CI runner |
|---|---|---|---|
| Added latency, p99 | at most 5 ms | 0.63 ms | 1.30 ms |
| Added time to first token, p99 | at most 10 ms | 0.77 ms | 1.31 ms |
| Sidecar working set, idle | at most 64 MiB | 7.3 MiB | 6.4 MiB |

The test fails when a request fails or when the idle sidecar's working set
exceeds 64 MiB.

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

The `Performance` workflow runs the test weekly and on demand on a
GitHub-hosted runner and publishes the results in the run's summary; absolute
numbers there vary with the runner.

The measurement relies on:

- `test/e2e/loadgen`, the load generator, which reports latency percentiles
  and, for streamed requests, the time to the first server-sent event, for
  sequential requests and for concurrent requests;
- the kubelet's summary API, sampled every two seconds, for the sidecar's
  working set: before the load starts for the idle value, and throughout for
  the peak.
