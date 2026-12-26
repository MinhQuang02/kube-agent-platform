// Package event defines the step events that the data plane emits for every
// governed request, which make up the flight recorder of a run.
package event

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// Kind is the kind of a step.
type Kind string

// Step kinds.
const (
	KindModelCall Kind = "ModelCall"
	KindToolCall  Kind = "ToolCall"
	KindEgress    Kind = "Egress"
	KindRunEnded  Kind = "RunEnded"

	// Runtime kinds are observed in agent containers by the node agent rather
	// than governed by the sidecar.
	KindProcessExec    Kind = "ProcessExec"
	KindNetworkConnect Kind = "NetworkConnect"
	KindFileAccess     Kind = "FileAccess"
)

// IsRuntime reports whether steps of the kind are runtime events observed in
// agent containers.
func (k Kind) IsRuntime() bool {
	return k == KindProcessExec || k == KindNetworkConnect || k == KindFileAccess
}

// File access operations.
const (
	FileRead  = "Read"
	FileWrite = "Write"
)

// Decision is the authorization outcome of a step.
type Decision struct {
	Allowed bool               `json:"allowed"`
	Source  policy.Source      `json:"source,omitempty"`
	Reason  string             `json:"reason,omitempty"`
	Policy  string             `json:"policy,omitempty"`
	Rule    string             `json:"rule,omitempty"`
	Limit   string             `json:"limit,omitempty"`
	Budget  string             `json:"budget,omitempty"`
	Matches []policy.RuleMatch `json:"matches,omitempty"`
}

// FromPolicy converts a policy decision.
func FromPolicy(d policy.Decision) Decision {
	return Decision{
		Allowed: d.Allowed,
		Source:  d.Source,
		Reason:  d.Reason,
		Policy:  d.Policy,
		Rule:    d.Rule,
		Matches: d.Matches,
	}
}

// Usage is the token usage and cost of a model call.
type Usage struct {
	InputTokens       int64 `json:"inputTokens"`
	CachedInputTokens int64 `json:"cachedInputTokens,omitempty"`
	CacheWriteTokens  int64 `json:"cacheWriteTokens,omitempty"`
	OutputTokens      int64 `json:"outputTokens"`
	// CostMicros is the cost in millionths of a US dollar.
	CostMicros int64 `json:"costMicros"`
}

// Step is one governed request of a run.
type Step struct {
	// ID identifies the step, so that a step delivered more than once is
	// recorded once.
	ID        string                `json:"id,omitempty"`
	Time      time.Time             `json:"time"`
	Kind      Kind                  `json:"kind"`
	Namespace string                `json:"namespace"`
	Agent     string                `json:"agent"`
	Mode      kapv1alpha1.AgentMode `json:"mode,omitempty"`
	Pod       string                `json:"pod,omitempty"`
	RunID     string                `json:"runID"`
	// TraceParent is the W3C trace context of the inbound request that
	// started the run, so that the run's spans join the caller's trace.
	TraceParent string `json:"traceParent,omitempty"`

	// Model calls.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Stream   bool   `json:"stream,omitempty"`
	Usage    *Usage `json:"usage,omitempty"`

	// Tool calls.
	Server        string `json:"server,omitempty"`
	Tool          string `json:"tool,omitempty"`
	ToolResultErr bool   `json:"toolResultError,omitempty"`
	// Approval records the approval of a tool call that a RequireApproval
	// rule held.
	Approval *Approval `json:"approval,omitempty"`

	// Egress and network connections. Host is the destination address of
	// network connections.
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`

	// Runtime events.
	Process *Process `json:"process,omitempty"`
	// Path and Operation describe file accesses.
	Path      string `json:"path,omitempty"`
	Operation string `json:"operation,omitempty"`

	Decision   Decision `json:"decision"`
	StatusCode int      `json:"statusCode,omitempty"`
	DurationMS int64    `json:"durationMs"`
	Error      string   `json:"error,omitempty"`

	// Request and Response hold redacted payloads when payload capture is Full.
	Request  json.RawMessage `json:"request,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`

	// RunUsage summarizes a finished run in RunEnded steps.
	RunUsage *RunUsage `json:"runUsage,omitempty"`
}

// Approval is the approval of a held tool call.
type Approval struct {
	// ID is the approval's name in the records API.
	ID string `json:"id"`
	// State is the state of the approval when the call was answered:
	// Pending if the agent stopped waiting before a decision.
	State    string `json:"state"`
	Reviewer string `json:"reviewer,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// WaitMS is how long the call was held.
	WaitMS int64 `json:"waitMs"`
}

// Process is the process that caused a runtime event.
type Process struct {
	Container string `json:"container,omitempty"`
	Binary    string `json:"binary"`
	// Arguments are recorded when payload capture is Full.
	Arguments string `json:"arguments,omitempty"`
	PID       uint32 `json:"pid,omitempty"`
	UID       uint32 `json:"uid"`
	Cwd       string `json:"cwd,omitempty"`
	// Parent is the binary of the parent process.
	Parent string `json:"parent,omitempty"`
}

// RunUsage summarizes a finished run.
type RunUsage struct {
	Steps      int64 `json:"steps"`
	ToolCalls  int64 `json:"toolCalls"`
	Tokens     int64 `json:"tokens"`
	CostMicros int64 `json:"costMicros"`
	// StartedAt is when the sidecar first saw the run.
	StartedAt time.Time `json:"startedAt,omitzero"`
}

// Sink receives step events. Emit must not block the request path.
type Sink interface {
	Emit(Step)
}

// SinkFunc adapts a function to the Sink interface.
type SinkFunc func(Step)

// Emit calls f.
func (f SinkFunc) Emit(s Step) { f(s) }

// Sinks sends every step to each of its sinks.
type Sinks []Sink

// Emit implements Sink.
func (ss Sinks) Emit(s Step) {
	for _, sink := range ss {
		sink.Emit(s)
	}
}

// LogSink writes steps as structured log records.
type LogSink struct {
	Logger *slog.Logger
}

// Emit logs the step.
func (l LogSink) Emit(s Step) {
	attrs := []slog.Attr{
		slog.String("kind", string(s.Kind)),
		slog.String("agent", s.Namespace+"/"+s.Agent),
		slog.String("run", s.RunID),
		slog.Bool("allowed", s.Decision.Allowed),
		slog.Int64("durationMs", s.DurationMS),
	}
	switch s.Kind {
	case KindModelCall:
		attrs = append(attrs, slog.String("provider", s.Provider), slog.String("model", s.Model))
	case KindToolCall:
		attrs = append(attrs, slog.String("server", s.Server), slog.String("tool", s.Tool))
	case KindEgress:
		attrs = append(attrs, slog.String("host", s.Host), slog.Int("port", s.Port))
	case KindRunEnded:
		if u := s.RunUsage; u != nil {
			attrs = append(attrs, slog.Int64("steps", u.Steps), slog.Int64("toolCalls", u.ToolCalls),
				slog.Int64("tokens", u.Tokens), slog.Int64("costMicros", u.CostMicros))
		}
	}
	if s.Usage != nil {
		attrs = append(attrs, slog.Int64("inputTokens", s.Usage.InputTokens+s.Usage.CachedInputTokens+s.Usage.CacheWriteTokens),
			slog.Int64("outputTokens", s.Usage.OutputTokens), slog.Int64("costMicros", s.Usage.CostMicros))
	}
	if !s.Decision.Allowed && s.Decision.Reason != "" {
		attrs = append(attrs, slog.String("reason", s.Decision.Reason))
	}
	if s.Error != "" {
		attrs = append(attrs, slog.String("error", s.Error))
	}
	l.Logger.LogAttrs(context.Background(), slog.LevelInfo, "step", attrs...)
}

// RuntimeEvent is a runtime event that the node agent observed in a container
// of a governed pod. The server attributes it to the pod's agent and records
// it as a step.
type RuntimeEvent struct {
	// ID identifies the event, so that an event delivered more than once is
	// recorded once.
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Kind      Kind      `json:"kind"`
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	// ContainerID is the container runtime's ID of the container, prefixed
	// with the runtime, such as containerd://.
	ContainerID string  `json:"containerID,omitempty"`
	Process     Process `json:"process"`
	Host        string  `json:"host,omitempty"`
	Port        int     `json:"port,omitempty"`
	Path        string  `json:"path,omitempty"`
	Operation   string  `json:"operation,omitempty"`
}

// Target describes what a step acted on: a model, a tool, a host and port, a
// program or a file. It is empty for steps without a target.
func (s *Step) Target() string {
	switch s.Kind {
	case KindModelCall:
		return s.Provider + "/" + s.Model
	case KindToolCall:
		return s.Server + "/" + s.Tool
	case KindEgress, KindNetworkConnect:
		if s.Port != 0 {
			return net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
		}
		return s.Host
	case KindProcessExec:
		if s.Process != nil {
			return strings.TrimSpace(s.Process.Binary + " " + s.Process.Arguments)
		}
	case KindFileAccess:
		return s.Path
	}
	return ""
}

// Outcome summarizes a step's decision: allowed, approved for held tool calls
// that a reviewer approved, denied with the deciding layer and rule, observed
// for runtime events, or empty for the end of a run.
func (s *Step) Outcome() string {
	switch {
	case s.Kind == KindRunEnded:
		return ""
	case s.Kind.IsRuntime():
		return "observed"
	case s.Decision.Allowed && s.Approval != nil:
		return "approved"
	case s.Decision.Allowed:
		return "allowed"
	}
	d := s.Decision
	by := []string{string(d.Source)}
	switch {
	case d.Policy != "":
		by = append(by, d.Policy+"/"+d.Rule)
	case d.Limit != "":
		by = append(by, d.Limit)
	case d.Budget != "":
		by = append(by, d.Budget)
	}
	return "denied (" + strings.Join(by, " ") + ")"
}
