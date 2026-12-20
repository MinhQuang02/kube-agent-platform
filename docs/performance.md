# Performance

Every model call, tool call and egress connection of a governed agent passes
through its sidecar. This page reports the latency the sidecar adds and the
resources it uses, and how to reproduce the measurements.

## Results

Measured with `TestSidecarOverhead` on a single-node kind cluster (Kubernetes
1.37, 16 CPUs). A load generator sends 2,000 chat completion requests, after
200 warm-up requests, with 8 concurrent connections to a mock model server
that answers immediately: once from a pod without a sidecar, then from a
governed task agent through its sidecar. The difference is the sidecar's
overhead.

| Request | Metric | Direct | Through the sidecar | Overhead |
|---|---|---|---|---|
| Unary | Latency p50 | 0.22 ms | 1.01 ms | 0.79 ms |
| Unary | Latency p99 | 0.92 ms | 2.50 ms | 1.57 ms |
| Streamed | Latency p50 | 0.28 ms | 1.22 ms | 0.94 ms |
| Streamed | Latency p99 | 1.07 ms | 2.84 ms | 1.77 ms |
| Streamed | Time to first event p50 | 0.27 ms | 1.11 ms | 0.84 ms |
| Streamed | Time to first event p99 | 1.06 ms | 2.71 ms | 1.66 ms |

| Resource | Value |
|---|---|
| Sidecar working set, idle | 6.1 MiB |
| Sidecar working set, peak under load | 7.0 MiB |
| Sidecar memory request and limit | 32 MiB, 256 MiB |

The overhead includes the iptables redirection, authorization against the
agent's grants and guardrails, run attribution and limits, usage accounting
from the response, credential injection and the step event. Streamed responses
are relayed as they arrive, so the sidecar adds to the time to the first token
only, not to the time between tokens.

Model calls typically take hundreds of milliseconds to seconds, so the sidecar
adds well under one percent to their latency. Throughput through one sidecar
with 8 connections exceeded 6,000 requests per second, far above what an agent
sends.

## Objectives

| Objective | Target | Result |
|---|---|---|
| Added latency, p99 | at most 5 ms | 1.57 ms |
| Added time to first token, p99 | at most 10 ms | 1.66 ms |
| Sidecar working set, idle | at most 64 MiB | 6.1 MiB |

The test fails when a request fails or when the idle sidecar's working set
exceeds 64 MiB.

## Reproducing

Against a cluster with the platform installed and the end-to-end images
loaded, as in the [contributing guide](../CONTRIBUTING.md):

```sh
make test-perf
```

Set `KAP_E2E_PERF_REPORT` to a file path to write the result table in
Markdown. The `Performance` workflow runs the test weekly and on demand on a
GitHub-hosted runner and publishes the table in the run's summary; absolute
numbers there vary with the runner.

The measurement relies on:

- `test/e2e/loadgen`, the load generator, which reports latency percentiles
  and, for streamed requests, the time to the first server-sent event;
- the kubelet's summary API, sampled every two seconds, for the sidecar's
  working set: before the load starts for the idle value, and throughout for
  the peak.
