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

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// Kind is the kind of a step.
type Kind string

// Step kinds.
const (
	KindModelCall Kind = "ModelCall"
	KindToolCall  Kind = "ToolCall"
	KindAgentCall Kind = "AgentCall"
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

// Fallback describes the replacement of the model of a call.
type Fallback struct {
	// RequestedModel is the model that the agent requested.
	RequestedModel string `json:"requestedModel"`
	// Budget is the AgentBudget that replaced it.
	Budget string `json:"budget"`
}

// Step is one governed request of a run.
type Step struct {
	// ID identifies the step, so that a step delivered more than once is
	// recorded once.
	ID        string               `json:"id,omitempty"`
	Time      time.Time            `json:"time"`
	Kind      Kind                 `json:"kind"`
	Namespace string               `json:"namespace"`
	Agent     string               `json:"agent"`
	Mode      kapv1beta1.AgentMode `json:"mode,omitempty"`
	Pod       string               `json:"pod,omitempty"`
	// Revision is the revision of the agent that the pod runs, if the agent
	// has revisions.
	Revision string `json:"revision,omitempty"`
	RunID    string `json:"runID"`
	// TraceParent is the W3C trace context of the inbound request that
	// started the run, so that the run's spans join the caller's trace.
	TraceParent string `json:"traceParent,omitempty"`
	// Origin identifies the call of another agent that started the run, if one
	// did.
	Origin *Origin `json:"origin,omitempty"`
	// User is the user that the run acts for, if it has one.
	User *User `json:"user,omitempty"`

	// Model calls.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Stream   bool   `json:"stream,omitempty"`
	Usage    *Usage `json:"usage,omitempty"`
	// Fallback is set if a budget replaced the requested model with Model.
	Fallback *Fallback `json:"fallback,omitempty"`

	// Tool calls.
	Server        string `json:"server,omitempty"`
	Tool          string `json:"tool,omitempty"`
	ToolResultErr bool   `json:"toolResultError,omitempty"`
	// Approval records the approval of a tool call that a RequireApproval
	// rule held.
	Approval *Approval `json:"approval,omitempty"`

	// Agent calls. Peer is the called agent, as <namespace>/<name>, and Method
	// the A2A method.
	Peer   string `json:"peer,omitempty"`
	Method string `json:"method,omitempty"`
	// TaskID and ContextID identify the task and the context of the message,
	// and TaskState is the last state of the task that the response reported,
	// as named by A2A 0.3, such as completed or input-required.
	TaskID    string `json:"taskID,omitempty"`
	ContextID string `json:"contextID,omitempty"`
	TaskState string `json:"taskState,omitempty"`
	// PeerRun is the run of the called agent that handled the message, as
	// reported by its sidecar.
	PeerRun string `json:"peerRun,omitempty"`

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

	// Request and Response hold the payloads when payload capture is Full. The server
	// redacts them before they are recorded.
	Request  json.RawMessage `json:"request,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`

	// RunUsage summarizes a finished run in RunEnded steps.
	RunUsage *RunUsage `json:"runUsage,omitempty"`
}

// RunRef identifies a run of an agent.
type RunRef struct {
	Namespace string `json:"namespace"`
	Agent     string `json:"agent"`
	Run       string `json:"run"`
}

// Origin identifies the call of an agent that started a run of another agent.
type Origin struct {
	// Parent is the run that made the call.
	Parent RunRef `json:"parent"`
	// Root is the run at the start of the chain of calls.
	Root RunRef `json:"root"`
	// Depth is the number of calls in the chain.
	Depth int `json:"depth"`
}

// User is an authenticated user of an agent.
type User struct {
	// Issuer and Subject identify the user: the iss and sub claims of the user's
	// token.
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	// Name is a name for display, if the identity provider's configuration names
	// a claim for it.
	Name string `json:"name,omitempty"`
}

// DisplayName returns the name of the user, or the subject if it is not known.
func (u *User) DisplayName() string {
	if u.Name != "" {
		return u.Name
	}
	return u.Subject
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
		if f := s.Fallback; f != nil {
			attrs = append(attrs, slog.String("requestedModel", f.RequestedModel), slog.String("budget", f.Budget))
		}
	case KindToolCall:
		attrs = append(attrs, slog.String("server", s.Server), slog.String("tool", s.Tool))
	case KindAgentCall:
		attrs = append(attrs, slog.String("peer", s.Peer), slog.String("method", s.Method))
		if s.TaskID != "" {
			attrs = append(attrs, slog.String("task", s.TaskID), slog.String("taskState", s.TaskState))
		}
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

// Target describes what a step acted on: a model, a tool, an agent, a host and
// port, a program or a file. It is empty for steps without a target.
func (s *Step) Target() string {
	switch s.Kind {
	case KindModelCall:
		return s.Provider + "/" + s.Model
	case KindToolCall:
		return s.Server + "/" + s.Tool
	case KindAgentCall:
		return s.Peer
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
