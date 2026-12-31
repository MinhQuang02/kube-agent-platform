// Package traces exports the steps of agent runs as OpenTelemetry spans that
// follow the semantic conventions for generative AI.
//
// Each run is a trace with an invoke_agent span, emitted when the run ends,
// and one child span per step: chat (or another model operation) for model
// calls, execute_tool for tool calls, invoke_agent for calls to other agents
// and connect for egress connections. A
// run that started from a request carrying a W3C trace context joins the
// caller's trace; otherwise trace and span IDs are derived from the run and
// step IDs, so spans exported by different server replicas fit together.
package traces

import (
	"net"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/version"
)

// ScopeName is the instrumentation scope of the exported spans.
const ScopeName = "github.com/MinhQuang02/kube-agent-platform"

// Attribute keys of the generative AI semantic conventions and of the
// platform.
const (
	attrOperation        = "gen_ai.operation.name"
	attrProvider         = "gen_ai.provider.name"
	attrRequestModel     = "gen_ai.request.model"
	attrInputTokens      = "gen_ai.usage.input_tokens"
	attrOutputTokens     = "gen_ai.usage.output_tokens"
	attrCacheReadTokens  = "gen_ai.usage.cache_read.input_tokens"
	attrCacheWriteTokens = "gen_ai.usage.cache_creation.input_tokens"
	attrAgentName        = "gen_ai.agent.name"
	attrAgentID          = "gen_ai.agent.id"
	attrToolName         = "gen_ai.tool.name"
	attrToolType         = "gen_ai.tool.type"
	attrMCPMethod        = "mcp.method.name"

	attrUserID   = "user.id"
	attrUserName = "user.name"

	attrRunID          = "kap.run.id"
	attrStepID         = "kap.step.id"
	attrAgentMode      = "kap.agent.mode"
	attrAgentRevision  = "kap.agent.revision"
	attrToolServer     = "kap.tool_server.name"
	attrCost           = "kap.cost.usd"
	attrStream         = "kap.model.stream"
	attrRequestedModel = "kap.model.requested"
	attrFallbackBudget = "kap.model.fallback_budget"
	attrAllowed        = "kap.decision.allowed"
	attrDecisionSource = "kap.decision.source"
	attrDecisionReason = "kap.decision.reason"
	attrPolicy         = "kap.policy.name"
	attrRule           = "kap.policy.rule"
	attrLimit          = "kap.limit"
	attrBudget         = "kap.budget.name"
	attrRunSteps       = "kap.run.steps"
	attrRunToolCalls   = "kap.run.tool_calls"
	attrRunTokens      = "kap.run.tokens"
	attrRunDepth       = "kap.run.depth"
	attrParentRun      = "kap.run.parent.id"
	attrParentAgent    = "kap.run.parent.agent"
	attrRootRun        = "kap.run.root.id"
	attrRootAgent      = "kap.run.root.agent"
	attrA2AMethod      = "kap.a2a.method"
	attrA2ATask        = "kap.a2a.task.id"
	attrA2AContext     = "kap.a2a.context.id"
	attrA2ATaskState   = "kap.a2a.task.state"
	attrPeerRun        = "kap.a2a.run.id"
	attrFileOperation  = "kap.file.operation"
	attrApprovalID     = "kap.approval.id"
	attrApprovalState  = "kap.approval.state"
	attrApprovalBy     = "kap.approval.reviewer"
	attrApprovalWait   = "kap.approval.wait_ms"
)

type runKey struct{ namespace, agent, run string }

// converter turns steps into spans. It remembers when runs started for
// RunEnded steps that do not carry their start.
type converter struct {
	mu        sync.Mutex
	starts    map[runKey]time.Time
	resources map[[2]string]*resource.Resource
	scope     instrumentation.Scope
}

func newConverter() *converter {
	return &converter{
		starts:    map[runKey]time.Time{},
		resources: map[[2]string]*resource.Resource{},
		scope:     instrumentation.Scope{Name: ScopeName, Version: version.Version, SchemaURL: semconv.SchemaURL},
	}
}

const maxTrackedRuns = 100000

// convert returns the spans of the steps.
func (c *converter) convert(steps []event.Step) []sdktrace.ReadOnlySpan {
	c.mu.Lock()
	defer c.mu.Unlock()
	spans := make([]sdktrace.ReadOnlySpan, 0, len(steps))
	for i := range steps {
		st := &steps[i]
		tc, hasParent := event.ParseTraceParent(st.TraceParent)
		if hasParent && !tc.Sampled {
			// The caller decided not to sample the trace.
			continue
		}
		if st.Kind.IsRuntime() && st.RunID == "" {
			// Runtime events of service agents belong to no run; a trace for
			// each of them would only add noise.
			continue
		}
		key := runKey{st.Namespace, st.Agent, st.RunID}
		if st.Kind == event.KindRunEnded {
			start := c.starts[key]
			delete(c.starts, key)
			if st.RunUsage != nil && !st.RunUsage.StartedAt.IsZero() {
				start = st.RunUsage.StartedAt
			}
			if start.IsZero() || start.After(st.Time) {
				start = st.Time
			}
			spans = append(spans, c.runSpan(st, tc, hasParent, start))
			continue
		}
		if st.RunID != "" {
			if s, ok := c.starts[key]; !ok || st.Time.Before(s) {
				if len(c.starts) < maxTrackedRuns || ok {
					c.starts[key] = st.Time
				}
			}
		}
		spans = append(spans, c.stepSpan(st, tc, hasParent))
	}
	return spans
}

// expire forgets runs that started before cutoff and never ended.
func (c *converter) expire(cutoff time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, start := range c.starts {
		if start.Before(cutoff) {
			delete(c.starts, k)
		}
	}
}

func (c *converter) resource(namespace, agent string) *resource.Resource {
	key := [2]string{namespace, agent}
	if r, ok := c.resources[key]; ok {
		return r
	}
	r := resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName(agent),
		semconv.ServiceNamespace(namespace),
		semconv.K8SNamespaceName(namespace),
	)
	if len(c.resources) < maxTrackedRuns {
		c.resources[key] = r
	}
	return r
}

// traceID returns the trace of a run: the caller's, or one derived from the
// run.
func traceID(st *event.Step, tc event.TraceContext, hasParent bool) trace.TraceID {
	if hasParent {
		return tc.TraceID
	}
	return event.RunTraceID(runRef(st))
}

func runSpanID(st *event.Step) trace.SpanID { return event.RunSpanID(runRef(st)) }

func runRef(st *event.Step) event.RunRef {
	return event.RunRef{Namespace: st.Namespace, Agent: st.Agent, Run: st.RunID}
}

func (c *converter) runSpan(st *event.Step, tc event.TraceContext, hasParent bool, start time.Time) sdktrace.ReadOnlySpan {
	tid := traceID(st, tc, hasParent)
	stub := tracetest.SpanStub{
		Name:        "invoke_agent " + st.Agent,
		SpanContext: spanContext(tid, runSpanID(st), false),
		SpanKind:    trace.SpanKindInternal,
		StartTime:   start,
		EndTime:     st.Time,
		Attributes: []attribute.KeyValue{
			attribute.String(attrOperation, "invoke_agent"),
			attribute.String(attrAgentName, st.Agent),
			attribute.String(attrAgentID, st.Namespace+"/"+st.Agent),
			attribute.String(attrRunID, st.RunID),
			attribute.String(attrAgentMode, string(st.Mode)),
		},
		Resource:             c.resource(st.Namespace, st.Agent),
		InstrumentationScope: c.scope,
	}
	if st.Mode == kapv1alpha1.AgentModeService {
		stub.SpanKind = trace.SpanKindServer
	}
	if hasParent {
		stub.Parent = spanContext(tid, tc.SpanID, true)
	}
	if st.Revision != "" {
		stub.Attributes = append(stub.Attributes, attribute.String(attrAgentRevision, st.Revision))
	}
	if u := st.User; u != nil {
		stub.Attributes = append(stub.Attributes, attribute.String(attrUserID, u.Subject))
		if u.Name != "" {
			stub.Attributes = append(stub.Attributes, attribute.String(attrUserName, u.Name))
		}
	}
	if o := st.Origin; o != nil {
		stub.Attributes = append(stub.Attributes,
			attribute.Int(attrRunDepth, o.Depth),
			attribute.String(attrParentRun, o.Parent.Run),
			attribute.String(attrParentAgent, o.Parent.Namespace+"/"+o.Parent.Agent),
			attribute.String(attrRootRun, o.Root.Run),
			attribute.String(attrRootAgent, o.Root.Namespace+"/"+o.Root.Agent),
		)
	}
	if u := st.RunUsage; u != nil {
		stub.Attributes = append(stub.Attributes,
			attribute.Int64(attrRunSteps, u.Steps),
			attribute.Int64(attrRunToolCalls, u.ToolCalls),
			attribute.Int64(attrRunTokens, u.Tokens),
			attribute.Float64(attrCost, money.Micros(u.CostMicros).Dollars()),
		)
	}
	return stub.Snapshot()
}

func (c *converter) stepSpan(st *event.Step, tc event.TraceContext, hasParent bool) sdktrace.ReadOnlySpan {
	var tid trace.TraceID
	var parent trace.SpanContext
	if st.RunID != "" {
		tid = traceID(st, tc, hasParent)
		parent = spanContext(tid, runSpanID(st), false)
	} else {
		// A step outside any run is a trace of its own.
		tid = event.StepTraceID(st.ID)
	}
	sid := trace.SpanID(event.StepSpanID(st.ID))
	stub := tracetest.SpanStub{
		SpanContext: spanContext(tid, sid, false),
		Parent:      parent,
		StartTime:   st.Time,
		EndTime:     st.Time.Add(time.Duration(st.DurationMS) * time.Millisecond),
		Attributes: []attribute.KeyValue{
			attribute.String(attrStepID, st.ID),
			attribute.String(attrRunID, st.RunID),
			attribute.String(string(semconv.K8SPodNameKey), st.Pod),
			attribute.Bool(attrAllowed, st.Decision.Allowed),
		},
		Resource:             c.resource(st.Namespace, st.Agent),
		InstrumentationScope: c.scope,
	}
	switch st.Kind {
	case event.KindModelCall:
		op := modelOperation(st.Endpoint)
		stub.Name = strings.TrimSpace(op + " " + st.Model)
		stub.SpanKind = trace.SpanKindClient
		stub.Attributes = append(stub.Attributes,
			attribute.String(attrOperation, op),
			attribute.String(attrProvider, st.Provider),
		)
		if st.Model != "" {
			stub.Attributes = append(stub.Attributes, attribute.String(attrRequestModel, st.Model))
		}
		if f := st.Fallback; f != nil {
			stub.Attributes = append(stub.Attributes,
				attribute.String(attrRequestedModel, f.RequestedModel),
				attribute.String(attrFallbackBudget, f.Budget),
			)
		}
		if st.Stream {
			stub.Attributes = append(stub.Attributes, attribute.Bool(attrStream, true))
		}
		if u := st.Usage; u != nil {
			stub.Attributes = append(stub.Attributes,
				attribute.Int64(attrInputTokens, u.InputTokens),
				attribute.Int64(attrOutputTokens, u.OutputTokens),
				attribute.Float64(attrCost, money.Micros(u.CostMicros).Dollars()),
			)
			if u.CachedInputTokens > 0 {
				stub.Attributes = append(stub.Attributes, attribute.Int64(attrCacheReadTokens, u.CachedInputTokens))
			}
			if u.CacheWriteTokens > 0 {
				stub.Attributes = append(stub.Attributes, attribute.Int64(attrCacheWriteTokens, u.CacheWriteTokens))
			}
		}
	case event.KindToolCall:
		stub.Name = "execute_tool " + st.Tool
		stub.SpanKind = trace.SpanKindInternal
		stub.Attributes = append(stub.Attributes,
			attribute.String(attrOperation, "execute_tool"),
			attribute.String(attrToolName, st.Tool),
			attribute.String(attrToolType, "extension"),
			attribute.String(attrMCPMethod, "tools/call"),
			attribute.String(attrToolServer, st.Server),
		)
		if a := st.Approval; a != nil {
			stub.Attributes = append(stub.Attributes, attribute.String(attrApprovalID, a.ID),
				attribute.String(attrApprovalState, a.State), attribute.Int64(attrApprovalWait, a.WaitMS))
			if a.Reviewer != "" {
				stub.Attributes = append(stub.Attributes, attribute.String(attrApprovalBy, a.Reviewer))
			}
		}
	case event.KindAgentCall:
		_, name, _ := strings.Cut(st.Peer, "/")
		stub.Name = "invoke_agent " + name
		stub.SpanKind = trace.SpanKindClient
		stub.Attributes = append(stub.Attributes,
			attribute.String(attrOperation, "invoke_agent"),
			attribute.String(attrAgentName, name),
			attribute.String(attrAgentID, st.Peer),
		)
		for _, kv := range []struct{ key, value string }{
			{attrA2AMethod, st.Method}, {attrA2ATask, st.TaskID}, {attrA2AContext, st.ContextID},
			{attrA2ATaskState, st.TaskState}, {attrPeerRun, st.PeerRun},
		} {
			if kv.value != "" {
				stub.Attributes = append(stub.Attributes, attribute.String(kv.key, kv.value))
			}
		}
	case event.KindEgress:
		stub.Name = "connect " + st.Host
		stub.SpanKind = trace.SpanKindClient
		stub.Attributes = append(stub.Attributes,
			semconv.ServerAddress(st.Host),
			semconv.NetworkTransportTCP,
		)
		if st.Port != 0 {
			stub.Attributes = append(stub.Attributes, semconv.ServerPort(st.Port))
		}
	case event.KindProcessExec:
		stub.Name = "exec " + path.Base(processBinary(st))
		stub.Attributes = append(stub.Attributes, processAttributes(st.Process)...)
	case event.KindNetworkConnect:
		stub.Name = "connect " + net.JoinHostPort(st.Host, strconv.Itoa(st.Port))
		stub.SpanKind = trace.SpanKindClient
		stub.Attributes = append(stub.Attributes, semconv.ServerAddress(st.Host), semconv.ServerPort(st.Port),
			semconv.NetworkTransportTCP)
		stub.Attributes = append(stub.Attributes, processAttributes(st.Process)...)
	case event.KindFileAccess:
		stub.Name = strings.ToLower(st.Operation) + " " + st.Path
		stub.Attributes = append(stub.Attributes, semconv.FilePath(st.Path), attribute.String(attrFileOperation, st.Operation))
		stub.Attributes = append(stub.Attributes, processAttributes(st.Process)...)
	default:
		stub.Name = string(st.Kind)
	}
	if st.StatusCode != 0 {
		stub.Attributes = append(stub.Attributes, semconv.HTTPResponseStatusCode(st.StatusCode))
	}
	stub.Status, stub.Attributes = status(st, stub.Attributes)
	return stub.Snapshot()
}

// status reports denials and failures as span errors.
func status(st *event.Step, attrs []attribute.KeyValue) (sdktrace.Status, []attribute.KeyValue) {
	d := st.Decision
	if !d.Allowed {
		attrs = append(attrs, attribute.String(attrDecisionSource, string(d.Source)), semconv.ErrorTypeKey.String("kap.denied"))
		for _, kv := range []struct{ key, value string }{
			{attrDecisionReason, d.Reason}, {attrPolicy, d.Policy}, {attrRule, d.Rule}, {attrLimit, d.Limit}, {attrBudget, d.Budget},
		} {
			if kv.value != "" {
				attrs = append(attrs, attribute.String(kv.key, kv.value))
			}
		}
		return sdktrace.Status{Code: codes.Error, Description: d.Reason}, attrs
	}
	switch {
	case st.StatusCode >= 400:
		attrs = append(attrs, semconv.ErrorTypeKey.String(strconv.Itoa(st.StatusCode)))
		return sdktrace.Status{Code: codes.Error, Description: st.Error}, attrs
	case st.Error != "":
		attrs = append(attrs, semconv.ErrorTypeOther)
		return sdktrace.Status{Code: codes.Error, Description: st.Error}, attrs
	case st.ToolResultErr:
		attrs = append(attrs, semconv.ErrorTypeKey.String("tool_error"))
		return sdktrace.Status{Code: codes.Error, Description: "the tool returned an error"}, attrs
	case st.TaskState == "failed" || st.TaskState == "rejected":
		attrs = append(attrs, semconv.ErrorTypeKey.String("task_"+st.TaskState))
		return sdktrace.Status{Code: codes.Error, Description: "the task was " + st.TaskState}, attrs
	}
	return sdktrace.Status{}, attrs
}

// modelOperation names the generative AI operation of a model endpoint.
func modelOperation(endpoint string) string {
	switch {
	case strings.Contains(endpoint, "embeddings"):
		return "embeddings"
	case strings.HasSuffix(endpoint, "/completions") && !strings.HasSuffix(endpoint, "/chat/completions"):
		return "text_completion"
	}
	return "chat"
}

func spanContext(tid trace.TraceID, sid trace.SpanID, remote bool) trace.SpanContext {
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, Remote: remote})
}

func processBinary(st *event.Step) string {
	if st.Process == nil {
		return ""
	}
	return st.Process.Binary
}

// processAttributes describes the process of a runtime event. Like other
// payloads, its arguments are not exported.
func processAttributes(p *event.Process) []attribute.KeyValue {
	if p == nil {
		return nil
	}
	attrs := []attribute.KeyValue{
		semconv.ProcessExecutablePath(p.Binary),
		semconv.ProcessUserID(int(p.UID)),
	}
	if p.PID != 0 {
		attrs = append(attrs, semconv.ProcessPID(int(p.PID)))
	}
	if p.Cwd != "" {
		attrs = append(attrs, semconv.ProcessWorkingDirectory(p.Cwd))
	}
	if p.Container != "" {
		attrs = append(attrs, semconv.K8SContainerName(p.Container))
	}
	return attrs
}
