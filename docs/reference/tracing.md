# Tracing reference

The server exports every run as an OpenTelemetry trace to an OTLP endpoint,
following the semantic conventions for generative AI. Traces show what an agent
did in the same backend as the rest of your services: Jaeger, Grafana Tempo,
Langfuse, Honeycomb or any other OTLP-compatible system.

## Configuration

The server reads the standard OpenTelemetry exporter environment variables from
the optional `kap-otel` ConfigMap and `kap-otel` Secret in the platform
namespace. Export is enabled when an endpoint is set:

```sh
kubectl -n kap-system create configmap kap-otel \
  --from-literal=OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability.svc:4318
kubectl -n kap-system rollout restart deployment/kap-server
```

Credentials such as API keys belong in the Secret:

```sh
kubectl -n kap-system create secret generic kap-otel \
  --from-literal=OTEL_EXPORTER_OTLP_HEADERS='authorization=Bearer <token>'
```

| Variable | Description |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | The collector endpoint. Export is disabled when neither is set. |
| `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL` | `http/protobuf` (default) or `grpc`. |
| `OTEL_EXPORTER_OTLP_HEADERS` | Headers sent with every export, such as credentials. |
| `OTEL_EXPORTER_OTLP_CERTIFICATE`, `OTEL_EXPORTER_OTLP_COMPRESSION`, `OTEL_EXPORTER_OTLP_TIMEOUT` | TLS trust, compression and timeout, as defined by OpenTelemetry. |
| `OTEL_TRACES_EXPORTER` | `none` disables the export. |

## Spans

Each run is a trace. Its root span covers the run and is exported when the run
ends; every step is a child span:

| Step | Span name | Kind | Main attributes |
|---|---|---|---|
| Run | `invoke_agent <agent>` | `SERVER` for service agents, `INTERNAL` otherwise | `gen_ai.operation.name=invoke_agent`, `gen_ai.agent.name`, `gen_ai.agent.id` (`<namespace>/<agent>`), `kap.run.steps`, `kap.run.tool_calls`, `kap.run.tokens`, `kap.cost.usd` |
| Model call | `chat <model>`, `embeddings <model>` or `text_completion <model>` | `CLIENT` | `gen_ai.operation.name`, `gen_ai.provider.name` (the ModelProvider's name), `gen_ai.request.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_creation.input_tokens`, `kap.cost.usd`, `http.response.status_code` |
| Tool call | `execute_tool <tool>` | `INTERNAL` | `gen_ai.operation.name=execute_tool`, `gen_ai.tool.name`, `gen_ai.tool.type=extension`, `mcp.method.name=tools/call`, `kap.tool_server.name` |
| Call to another agent | `invoke_agent <agent>` | `CLIENT` | `gen_ai.operation.name=invoke_agent`, `gen_ai.agent.name` and `gen_ai.agent.id` of the called agent, `kap.a2a.method`, `kap.a2a.task.id`, `kap.a2a.context.id`, `kap.a2a.task.state`, `kap.a2a.run.id` |
| Egress connection | `connect <host>` | `CLIENT` | `server.address`, `server.port`, `network.transport=tcp` |
| Process execution | `exec <program>` | `INTERNAL` | `process.executable.path`, `process.pid`, `process.user.id`, `process.working_directory`, `k8s.container.name` |
| Network connection | `connect <address>:<port>` | `CLIENT` | `server.address`, `server.port`, `network.transport=tcp`, and the process attributes |
| File access | `read <path>` or `write <path>` | `INTERNAL` | `file.path`, `kap.file.operation`, and the process attributes |

Process executions, network connections and file accesses are the
[runtime events](runtime-events.md) observed in the pods of task and
scheduled agents. Runtime events of service agents belong to no run and are
not exported.

Every step span also carries `kap.run.id`, `kap.step.id`, `k8s.pod.name` and
`kap.decision.allowed`. The resource of an agent's spans has `service.name`
set to the agent's name and `service.namespace` and `k8s.namespace.name` set to
its namespace.

The run spans of runs that a call of another agent started carry
`kap.run.depth`, `kap.run.parent.id`, `kap.run.parent.agent`, `kap.run.root.id`
and `kap.run.root.agent`.

The run spans of runs of a revision of the agent carry its name as `kap.agent.revision`.

The run spans of runs that [acted for a user](../concepts.md#acting-for-users) carry
the user's subject as `user.id` and, if it is known, the name as `user.name`. If the
tracing backend must not store personal data, remove these attributes in the
OpenTelemetry Collector.

Model calls whose model a [budget replaced](../concepts.md#model-fallback) carry the
requested model as `kap.model.requested` and the budget as `kap.model.fallback_budget`;
`gen_ai.request.model` is the model that was called.

A denied request has the span status `ERROR` with the reason as description,
`error.type=kap.denied`, and the attributes `kap.decision.source`,
`kap.decision.reason` and, where they apply, `kap.policy.name`,
`kap.policy.rule`, `kap.limit` and `kap.budget.name`. Upstream failures set
`error.type` to the HTTP status code, and tool results that report an error
set it to `tool_error`. A task that the called agent reports as failed or
rejected sets it to `task_failed` or `task_rejected`.

Tool calls held for approval carry `kap.approval.id`, `kap.approval.state`
(the state when the call was answered), `kap.approval.wait_ms` and, once
decided, `kap.approval.reviewer`.

Spans carry metadata only; prompts, completions, tool arguments and process
arguments are not exported.

## Trace context

When a request to a service agent carries a W3C `traceparent` header, the run
it starts joins the caller's trace: the run span is a child of the caller's
span, so the agent's model and tool calls appear inside the caller's trace.
Runs of callers that did not sample their trace are not exported. Without a
trace context, trace and span IDs are derived from the namespace, agent, run
and step IDs, so spans exported by different server replicas, or exported again
for a batch that a sidecar sent twice, belong to the same trace.

The agent receives the `traceparent` header unchanged, so an agent instrumented
with OpenTelemetry continues the same trace with its own spans.

When an agent calls another agent through the sidecar without a `traceparent`
header of its own, the sidecar adds one, so the run of the called agent is a
child of the call and a chain of calls between agents is one trace.

## Delivery

Spans are exported in batches every two seconds or when 512 spans are queued.
Exporting never delays or fails the recording of steps: when 20000 spans are
waiting, or when an export fails, spans are dropped and counted in
`kap_trace_spans_dropped_total`; see the [metrics reference](metrics.md). The
run span is exported when the run ends; runs that never end, for example
because their pod was deleted, have step spans without their root.
