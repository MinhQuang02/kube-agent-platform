package traces

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

var t0 = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

const callerTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func runSteps(traceParent string) []event.Step {
	base := event.Step{Namespace: "team-a", Agent: "triage", Mode: kapv1alpha1.AgentModeService, Pod: "triage-7d9", RunID: "run-1", TraceParent: traceParent}
	model, tool, egress, ended := base, base, base, base
	model.ID, model.Kind, model.Time, model.DurationMS = "s1", event.KindModelCall, t0.Add(100*time.Millisecond), 800
	model.Provider, model.Model, model.Endpoint, model.StatusCode = "openai", "gpt-4.1-mini", "/chat/completions", 200
	model.Usage = &event.Usage{InputTokens: 900, OutputTokens: 100, CachedInputTokens: 300, CostMicros: 3155}
	model.Decision = event.Decision{Allowed: true}
	tool.ID, tool.Kind, tool.Time, tool.DurationMS = "s2", event.KindToolCall, t0.Add(time.Second), 0
	tool.Server, tool.Tool = "tickets", "close_ticket"
	tool.Decision = event.Decision{Source: policy.SourcePolicy, Policy: "ticket-safety", Rule: "no-bulk-close", Reason: "bulk close requires review"}
	tool.Approval = &event.Approval{ID: "ap-1", State: "Denied", Reviewer: "alice", WaitMS: 42000}
	egress.ID, egress.Kind, egress.Time, egress.DurationMS = "s3", event.KindEgress, t0.Add(1200*time.Millisecond), 30
	egress.Host, egress.Port, egress.Decision = "pypi.org", 443, event.Decision{Allowed: true}
	ended.ID, ended.Kind, ended.Time = "s4", event.KindRunEnded, t0.Add(2*time.Second)
	ended.Decision = event.Decision{Allowed: true}
	ended.RunUsage = &event.RunUsage{Steps: 3, ToolCalls: 1, Tokens: 1000, CostMicros: 3155, StartedAt: t0}
	return []event.Step{model, tool, egress, ended}
}

func attrs(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[kv.Key] = kv.Value
	}
	return m
}

func TestConvertRun(t *testing.T) {
	spans := newConverter().convert(runSteps(""))
	if len(spans) != 4 {
		t.Fatalf("got %d spans", len(spans))
	}
	model, tool, egress, root := spans[0], spans[1], spans[2], spans[3]

	if root.Name() != "invoke_agent triage" || root.SpanKind() != trace.SpanKindServer ||
		!root.StartTime().Equal(t0) || !root.EndTime().Equal(t0.Add(2*time.Second)) || root.Parent().IsValid() {
		t.Errorf("root = %s %v %v-%v parent %v", root.Name(), root.SpanKind(), root.StartTime(), root.EndTime(), root.Parent())
	}
	ra := attrs(root)
	if ra["gen_ai.operation.name"].AsString() != "invoke_agent" || ra["gen_ai.agent.id"].AsString() != "team-a/triage" ||
		ra["kap.run.steps"].AsInt64() != 3 || ra["kap.cost.usd"].AsFloat64() != 0.003155 {
		t.Errorf("root attributes = %v", ra)
	}
	for _, s := range []sdktrace.ReadOnlySpan{model, tool, egress} {
		if s.SpanContext().TraceID() != root.SpanContext().TraceID() || s.Parent().SpanID() != root.SpanContext().SpanID() {
			t.Errorf("%s is not a child of the run span", s.Name())
		}
	}
	if svc, _ := root.Resource().Set().Value("service.name"); svc.AsString() != "triage" {
		t.Errorf("resource = %v", root.Resource())
	}

	ma := attrs(model)
	if model.Name() != "chat gpt-4.1-mini" || model.SpanKind() != trace.SpanKindClient ||
		!model.EndTime().Equal(t0.Add(900*time.Millisecond)) || model.Status().Code != codes.Unset ||
		ma["gen_ai.provider.name"].AsString() != "openai" || ma["gen_ai.usage.input_tokens"].AsInt64() != 900 ||
		ma["gen_ai.usage.output_tokens"].AsInt64() != 100 || ma["gen_ai.usage.cache_read.input_tokens"].AsInt64() != 300 ||
		ma["http.response.status_code"].AsInt64() != 200 || ma["k8s.pod.name"].AsString() != "triage-7d9" {
		t.Errorf("model span = %s %v", model.Name(), ma)
	}

	ta := attrs(tool)
	if tool.Name() != "execute_tool close_ticket" || tool.Status().Code != codes.Error || tool.Status().Description != "bulk close requires review" ||
		ta["gen_ai.tool.name"].AsString() != "close_ticket" || ta["kap.decision.allowed"].AsBool() ||
		ta["kap.decision.source"].AsString() != "Policy" || ta["kap.policy.rule"].AsString() != "no-bulk-close" ||
		ta["error.type"].AsString() != "kap.denied" || ta["kap.approval.id"].AsString() != "ap-1" ||
		ta["kap.approval.state"].AsString() != "Denied" || ta["kap.approval.reviewer"].AsString() != "alice" ||
		ta["kap.approval.wait_ms"].AsInt64() != 42000 {
		t.Errorf("tool span = %s %v %v", tool.Name(), tool.Status(), ta)
	}

	ea := attrs(egress)
	if egress.Name() != "connect pypi.org" || ea["server.address"].AsString() != "pypi.org" || ea["server.port"].AsInt64() != 443 {
		t.Errorf("egress span = %s %v", egress.Name(), ea)
	}

	// IDs are derived from the run and the steps, so redelivered steps and
	// spans exported by other replicas match.
	again := newConverter().convert(runSteps(""))
	if !again[0].SpanContext().Equal(model.SpanContext()) || !again[3].SpanContext().Equal(root.SpanContext()) {
		t.Error("span IDs are not deterministic")
	}
}

func TestConvertRuntimeEvents(t *testing.T) {
	base := event.Step{Namespace: "team-a", Agent: "builder", Mode: kapv1alpha1.AgentModeTask, Pod: "builder-x", RunID: "pod-uid",
		Decision: event.Decision{Allowed: true},
		Process:  &event.Process{Container: "agent", Binary: "/usr/bin/curl", Arguments: "https://example.com", PID: 42, UID: 1000, Cwd: "/work"}}
	exec, connect, file, service := base, base, base, base
	exec.ID, exec.Kind, exec.Time = "rt-1", event.KindProcessExec, t0
	connect.ID, connect.Kind, connect.Time, connect.Host, connect.Port = "rt-2", event.KindNetworkConnect, t0, "203.0.113.7", 443
	file.ID, file.Kind, file.Time, file.Path, file.Operation = "rt-3", event.KindFileAccess, t0, "/var/run/secrets/app/key", event.FileRead
	service.ID, service.Kind, service.Time, service.RunID = "rt-4", event.KindProcessExec, t0, ""

	spans := newConverter().convert([]event.Step{exec, connect, file, service})
	if len(spans) != 3 {
		t.Fatalf("got %d spans, want the service agent's event skipped", len(spans))
	}
	for i, want := range []string{"exec curl", "connect 203.0.113.7:443", "read /var/run/secrets/app/key"} {
		if spans[i].Name() != want {
			t.Errorf("span %d = %q, want %q", i, spans[i].Name(), want)
		}
		if !spans[i].Parent().IsValid() {
			t.Errorf("span %q has no run parent", spans[i].Name())
		}
	}
	a := attrs(spans[0])
	if a["process.executable.path"].AsString() != "/usr/bin/curl" || a["process.pid"].AsInt64() != 42 ||
		a["k8s.container.name"].AsString() != "agent" {
		t.Errorf("exec attributes = %v", a)
	}
	if _, ok := a["process.command_line"]; ok {
		t.Error("process arguments were exported")
	}
	if a := attrs(spans[1]); a["server.address"].AsString() != "203.0.113.7" || a["server.port"].AsInt64() != 443 {
		t.Errorf("connect attributes = %v", a)
	}
	if a := attrs(spans[2]); a["file.path"].AsString() != "/var/run/secrets/app/key" || a["kap.file.operation"].AsString() != "Read" {
		t.Errorf("file attributes = %v", a)
	}
}

func TestConvertJoinsCallerTrace(t *testing.T) {
	spans := newConverter().convert(runSteps(callerTrace))
	root := spans[3]
	if got := root.SpanContext().TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("trace = %s", got)
	}
	if p := root.Parent(); !p.IsRemote() || p.SpanID().String() != "00f067aa0ba902b7" {
		t.Errorf("root parent = %v", p)
	}
	if spans[0].SpanContext().TraceID() != root.SpanContext().TraceID() {
		t.Error("step span is not in the caller's trace")
	}

	// Unsampled caller traces are not exported.
	if spans := newConverter().convert(runSteps("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00")); len(spans) != 0 {
		t.Errorf("unsampled trace exported %d spans", len(spans))
	}
}

func TestConvertRunStartWithoutSidecarStart(t *testing.T) {
	c := newConverter()
	steps := runSteps("")
	steps[3].RunUsage.StartedAt = time.Time{}
	c.convert(steps[:3])
	root := c.convert(steps[3:])[0]
	if !root.StartTime().Equal(t0.Add(100 * time.Millisecond)) {
		t.Errorf("run start = %v, want the first step", root.StartTime())
	}
	// A run whose start was never seen starts when it ends.
	if root := newConverter().convert(steps[3:])[0]; !root.StartTime().Equal(root.EndTime()) {
		t.Errorf("unknown start = %v", root.StartTime())
	}
	c.convert(steps[:1])
	c.expire(t0.Add(time.Hour))
	if len(c.starts) != 0 {
		t.Error("stale run starts were kept")
	}
}

func TestConvertStepWithoutRunAndFailures(t *testing.T) {
	steps := []event.Step{
		{ID: "e1", Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", Host: "example.com", Time: t0,
			Decision: event.Decision{Source: policy.SourceCapability, Reason: "not granted"}},
		{ID: "m1", Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", RunID: "run-2", Time: t0,
			Endpoint: "/v1/embeddings", Model: "text-embedding-3-small", StatusCode: 503, Error: "upstream unavailable", Decision: event.Decision{Allowed: true}},
		{ID: "t1", Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage", RunID: "run-2", Time: t0, Tool: "search",
			ToolResultErr: true, Decision: event.Decision{Allowed: true}},
	}
	spans := newConverter().convert(steps)
	if spans[0].Parent().IsValid() || spans[0].Status().Code != codes.Error {
		t.Errorf("step outside a run = parent %v status %v", spans[0].Parent(), spans[0].Status())
	}
	if spans[1].Name() != "embeddings text-embedding-3-small" || attrs(spans[1])["error.type"].AsString() != "503" {
		t.Errorf("failed model call = %s %v", spans[1].Name(), attrs(spans[1]))
	}
	if attrs(spans[2])["error.type"].AsString() != "tool_error" || spans[2].Status().Code != codes.Error {
		t.Errorf("tool error = %v", attrs(spans[2]))
	}
	if modelOperation("/v1/completions") != "text_completion" || modelOperation("/v1/messages") != "chat" {
		t.Error("model operations")
	}
}

type failingExporter struct {
	*tracetest.InMemoryExporter
	fail bool
}

func (f *failingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if f.fail {
		return errors.New("collector unavailable")
	}
	return f.InMemoryExporter.ExportSpans(ctx, spans)
}

func TestExporter(t *testing.T) {
	mem := &failingExporter{InMemoryExporter: tracetest.NewInMemoryExporter()}
	reg := prometheus.NewRegistry()
	e := New(mem, Options{Metrics: reg, BatchSize: 2, QueueSize: 6, Interval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Start(ctx) }()

	if err := e.Record(ctx, runSteps("")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(mem.GetSpans()) < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(mem.GetSpans()); n != 4 {
		t.Fatalf("exported %d spans", n)
	}
	if got := testutil.ToFloat64(e.exported); got != 4 {
		t.Errorf("exported counter = %v", got)
	}

	// Failed exports drop their spans.
	mem.fail = true
	_ = e.Record(ctx, runSteps("")[:2])
	for testutil.ToFloat64(e.dropped.WithLabelValues("export_failed")) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := testutil.ToFloat64(e.dropped.WithLabelValues("export_failed")); got != 2 {
		t.Errorf("export failures = %v", got)
	}

	// Spans beyond the queue are dropped; the rest is exported at shutdown.
	mem.fail = false
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	stopped := New(tracetest.NewInMemoryExporter(), Options{QueueSize: 3})
	_ = stopped.Record(context.Background(), runSteps(""))
	if got := testutil.ToFloat64(stopped.dropped.WithLabelValues("queue_full")); got != 1 {
		t.Errorf("queue overflow = %v", got)
	}
}

func TestNewOTLPExporter(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	if exp, err := NewOTLPExporter(context.Background()); exp != nil || err != nil {
		t.Errorf("without an endpoint = %v, %v", exp, err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector.invalid:4318")
	for protocol, ok := range map[string]bool{"": true, "http/protobuf": true, "grpc": true, "http/json": false} {
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", protocol)
		exp, err := NewOTLPExporter(context.Background())
		if (err == nil) != ok || (exp != nil) != ok {
			t.Errorf("protocol %q = %v, %v", protocol, exp, err)
		}
	}
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	if exp, _ := NewOTLPExporter(context.Background()); exp != nil {
		t.Error("exporter created although disabled")
	}
}

func TestConvertAgentCall(t *testing.T) {
	caller := event.Step{ID: "call", Kind: event.KindAgentCall, Time: t0, DurationMS: 900, Namespace: "team-a", Agent: "planner",
		Mode: kapv1alpha1.AgentModeService, RunID: "p1", Peer: "team-b/researcher", Method: "message/send", TaskID: "t1",
		TaskState: "completed", PeerRun: "r1", StatusCode: 200, Decision: event.Decision{Allowed: true}}
	parent := event.RunRef{Namespace: "team-a", Agent: "planner", Run: "p1"}
	callee := event.Step{ID: "end", Kind: event.KindRunEnded, Time: t0.Add(time.Second), Namespace: "team-b", Agent: "researcher",
		Mode: kapv1alpha1.AgentModeService, RunID: "r1", TraceParent: event.StepContext(parent, "", caller.ID).String(),
		Origin: &event.Origin{Parent: parent, Root: parent, Depth: 1}, User: &event.User{Issuer: "https://login", Subject: "u-1", Name: "alice"},
		Revision: "researcher-2", Decision: event.Decision{Allowed: true}}
	failed := caller
	failed.ID, failed.TaskState = "failed", "failed"
	spans := newConverter().convert([]event.Step{caller, callee, failed})
	if len(spans) != 3 {
		t.Fatalf("got %d spans", len(spans))
	}
	call, run := spans[0], spans[1]
	a := attrs(call)
	if call.Name() != "invoke_agent researcher" || call.SpanKind() != trace.SpanKindClient || call.Status().Code != codes.Unset ||
		a["gen_ai.agent.id"].AsString() != "team-b/researcher" || a["kap.a2a.task.id"].AsString() != "t1" || a["kap.a2a.run.id"].AsString() != "r1" {
		t.Errorf("call = %s %v %v", call.Name(), call.Status(), a)
	}
	if run.Parent().SpanID() != call.SpanContext().SpanID() || run.SpanContext().TraceID() != call.SpanContext().TraceID() {
		t.Error("the run of the called agent is not a child of the call")
	}
	if got := attrs(run)["kap.agent.revision"].AsString(); got != "researcher-2" {
		t.Errorf("revision = %q", got)
	}
	if a := attrs(run); a["user.id"].AsString() != "u-1" || a["user.name"].AsString() != "alice" {
		t.Errorf("user attributes = %v", a)
	}
	if a := attrs(run); a["kap.run.depth"].AsInt64() != 1 || a["kap.run.parent.agent"].AsString() != "team-a/planner" || a["kap.run.root.id"].AsString() != "p1" {
		t.Errorf("run attributes = %v", a)
	}
	if spans[2].Status().Code != codes.Error || attrs(spans[2])["error.type"].AsString() != "task_failed" {
		t.Errorf("failed task = %v", spans[2].Status())
	}
}

func TestConvertFallback(t *testing.T) {
	spans := newConverter().convert([]event.Step{{ID: "m1", Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", RunID: "run-2", Time: t0,
		Provider: "openai", Model: "gpt-5-mini", Fallback: &event.Fallback{RequestedModel: "gpt-5", Budget: "team"}, Decision: event.Decision{Allowed: true}}})
	a := attrs(spans[0])
	if a[attrRequestModel].AsString() != "gpt-5-mini" || a["kap.model.requested"].AsString() != "gpt-5" || a["kap.model.fallback_budget"].AsString() != "team" {
		t.Errorf("attributes = %v", a)
	}
}
