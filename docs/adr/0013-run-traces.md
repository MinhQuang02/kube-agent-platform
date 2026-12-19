# 0013. Export runs as OpenTelemetry traces from the server

- Status: Accepted
- Date: 2026-12-19

## Context

Operators want to see what agents do in the tracing systems they already use,
next to the services that call agents. Agents are opaque workloads
([ADR 0002](0002-govern-agents-as-opaque-workloads.md)): some are instrumented
with OpenTelemetry, most are not, and their instrumentation cannot be trusted
to report what the platform decided. Every governed request already produces a
step event that reaches the server.

## Decision

The server converts step events into spans and exports them over OTLP, with
the exporter configured by the standard OpenTelemetry environment variables
from the optional `kap-otel` ConfigMap and Secret.

- **Span model.** A run is a trace with an `invoke_agent` root span and one
  child span per step, named and attributed according to the semantic
  conventions for generative AI (`chat`, `embeddings`, `text_completion`,
  `execute_tool`) and, for egress connections, the network conventions.
  Decisions are platform attributes; denials and failures set the span status
  to `ERROR`.
- **Identifiers.** Without a caller trace, the trace ID and the run span ID
  are derived from the namespace, agent and run ID, and step span IDs from
  step IDs, by SHA-256. Any server replica can therefore export any step of a
  run without shared state, and redelivered steps produce the same span IDs.
- **Trace context.** The sidecar records the W3C `traceparent` of the inbound
  request that starts a run on every step of the run. The run then uses the
  caller's trace ID, its run span is a child of the caller's span, and the
  caller's sampling decision applies.
- **Run timing.** `RunEnded` steps carry the time the sidecar first saw the
  run, so the run span can be exported when the run ends without the server
  remembering when it started.
- **Delivery.** Spans are queued after a batch of steps is recorded and
  exported in batches. Export failures and queue overflow drop spans and count
  them; they never delay or fail recording.

## Consequences

- Traces show every governed request of every agent, whether or not the agent
  is instrumented, and the decisions taken for them.
- Agents instrumented with OpenTelemetry and their callers share one trace
  when the caller propagates the trace context.
- The run span appears only when the run ends; a run whose pod disappears
  without ending has orphaned step spans.
- Spans carry metadata only; payload content stays in the flight recorder,
  under its access control.

## Alternatives considered

- Exporting spans from each sidecar puts OTLP endpoints, credentials and
  egress rules into every agent pod, and multiplies exporter connections.
- Creating spans with the OpenTelemetry SDK's tracer assigns random IDs, which
  prevents replicas from producing consistent traces without shared state.
