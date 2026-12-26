// Package run tracks the runs of an agent in the data plane and enforces their
// limits.
package run

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// Limits bounds the resources of a single run. Zero values mean unlimited.
type Limits struct {
	MaxSteps              int64
	MaxToolCalls          int64
	MaxTokens             int64
	MaxCost               money.Micros
	MaxDuration           time.Duration
	MaxIdenticalToolCalls int64
	// MaxDelegationDepth is the depth of the deepest run that an agent call may
	// start.
	MaxDelegationDepth int
}

// LimitsFrom converts the run limits of an Agent spec.
func LimitsFrom(spec *kapv1alpha1.RunLimits) (Limits, error) {
	l := Limits{MaxDelegationDepth: kapv1alpha1.DefaultMaxDelegationDepth}
	if spec == nil {
		return l, nil
	}
	if spec.MaxSteps != nil {
		l.MaxSteps = int64(*spec.MaxSteps)
	}
	if spec.MaxToolCalls != nil {
		l.MaxToolCalls = int64(*spec.MaxToolCalls)
	}
	if spec.MaxTokens != nil {
		l.MaxTokens = *spec.MaxTokens
	}
	if spec.MaxCost != nil {
		c, err := money.Parse(string(*spec.MaxCost))
		if err != nil {
			return l, fmt.Errorf("maxCost: %w", err)
		}
		l.MaxCost = c
	}
	if spec.MaxDuration != nil {
		l.MaxDuration = spec.MaxDuration.Duration
	}
	if spec.MaxDelegationDepth != nil {
		l.MaxDelegationDepth = int(*spec.MaxDelegationDepth)
	}
	if spec.LoopDetection != nil {
		l.MaxIdenticalToolCalls = int64(spec.LoopDetection.MaxIdenticalToolCalls)
	}
	return l, nil
}

// Limit names a run limit.
type Limit string

// Run limits that can be exceeded.
const (
	LimitSteps              Limit = "maxSteps"
	LimitToolCalls          Limit = "maxToolCalls"
	LimitTokens             Limit = "maxTokens"
	LimitCost               Limit = "maxCost"
	LimitDuration           Limit = "maxDuration"
	LimitIdenticalToolCalls Limit = "loopDetection"
	LimitDelegationDepth    Limit = "maxDelegationDepth"
)

// LimitError reports that a request was rejected because of a run limit.
type LimitError struct {
	RunID string
	Limit Limit
	msg   string
}

func (e *LimitError) Error() string { return e.msg }

// StoppedError reports that a request was rejected because its run was stopped.
type StoppedError struct {
	RunID  string
	Reason string
}

func (e *StoppedError) Error() string {
	return fmt.Sprintf("run %s was stopped: %s", e.RunID, e.Reason)
}

// IsRejection reports whether err is a LimitError or a StoppedError.
func IsRejection(err error) bool {
	var le *LimitError
	var se *StoppedError
	return errors.As(err, &le) || errors.As(err, &se)
}

// Usage summarizes the resources consumed by a run.
type Usage struct {
	// Requests counts every governed request of the run, allowed or denied,
	// including egress connections.
	Requests  int64
	Steps     int64
	ToolCalls int64
	Tokens    int64
	Cost      money.Micros
	// Started is when the run was first seen.
	Started time.Time
	// TraceParent is the W3C trace context of the request that started the
	// run, if it carried one.
	TraceParent string
	// Kept reports whether the run is reported even if it made no governed
	// request.
	Kept bool
}

// Run is the state of one run.
type Run struct {
	id      string
	started time.Time

	mu             sync.Mutex
	usage          Usage
	lastActive     time.Time
	identicalCalls map[[sha256.Size]byte]int64
	stopReason     string
	traceParent    string
	kept           bool
}

// ID returns the run ID.
func (r *Run) ID() string { return r.id }

// Tracker holds the active runs of one agent. It is safe for concurrent use.
type Tracker struct {
	now func() time.Time

	mu     sync.Mutex
	limits Limits
	runs   map[string]*Run
}

// NewTracker returns a tracker that enforces the given limits.
func NewTracker(limits Limits) *Tracker {
	return &Tracker{now: time.Now, limits: limits, runs: map[string]*Run{}}
}

// SetLimits replaces the limits. They apply to subsequent requests of all runs.
func (t *Tracker) SetLimits(l Limits) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.limits = l
}

func (t *Tracker) currentLimits() Limits {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.limits
}

// Run returns the run with the given ID, starting it if it is not active.
func (t *Tracker) Run(id string) *Run {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.runs[id]
	if !ok {
		now := t.now()
		r = &Run{id: id, started: now, lastActive: now, identicalCalls: map[[sha256.Size]byte]int64{}}
		t.runs[id] = r
	}
	return r
}

// Observe counts a governed request of a run, starting the run if it is not
// active, so that a run that made only denied requests or egress connections
// is still reported when it ends.
func (t *Tracker) Observe(id string) {
	r := t.Run(id)
	now := t.now()
	r.mu.Lock()
	r.usage.Requests++
	r.lastActive = now
	r.mu.Unlock()
}

// Snapshot returns the state of a run for policy evaluation.
func (t *Tracker) Snapshot(r *Run) policy.Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return policy.Run{
		ID:        r.id,
		Steps:     r.usage.Steps,
		ToolCalls: r.usage.ToolCalls,
		Tokens:    r.usage.Tokens,
		Cost:      r.usage.Cost,
		Elapsed:   t.now().Sub(r.started),
	}
}

// AdmitModelCall checks the limits of the run and counts a new model call step.
func (t *Tracker) AdmitModelCall(r *Run) error {
	limits := t.currentLimits()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := t.checkCommon(r, limits); err != nil {
		return err
	}
	r.usage.Steps++
	r.lastActive = t.now()
	return nil
}

// AdmitToolCall checks the limits of the run, including loop detection, and
// counts a new tool call step.
func (t *Tracker) AdmitToolCall(r *Run, server, tool string, args map[string]any) error {
	limits := t.currentLimits()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := t.checkCommon(r, limits); err != nil {
		return err
	}
	if limits.MaxToolCalls > 0 && r.usage.ToolCalls >= limits.MaxToolCalls {
		return r.limitError(LimitToolCalls, "run reached its limit of %d tool calls", limits.MaxToolCalls)
	}
	key := callKey(server, tool, args)
	if limits.MaxIdenticalToolCalls > 0 && r.identicalCalls[key] >= limits.MaxIdenticalToolCalls {
		return r.limitError(LimitIdenticalToolCalls,
			"run repeated the same call of tool %s/%s %d times; loop detected", server, tool, r.identicalCalls[key])
	}
	r.identicalCalls[key]++
	r.usage.Steps++
	r.usage.ToolCalls++
	r.lastActive = t.now()
	return nil
}

// AdmitAgentCall checks the limits of the run, including loop detection, and
// counts a new call to another agent, which would start a run of the given
// depth. Content identifies the message among repetitions.
func (t *Tracker) AdmitAgentCall(r *Run, peer string, content map[string]any, depth int) error {
	limits := t.currentLimits()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := t.checkCommon(r, limits); err != nil {
		return err
	}
	if limits.MaxDelegationDepth > 0 && depth > limits.MaxDelegationDepth {
		return r.limitError(LimitDelegationDepth, "run reached its limit of %d agent calls in a chain of delegation", limits.MaxDelegationDepth)
	}
	key := callKey("a2a", peer, content)
	if limits.MaxIdenticalToolCalls > 0 && r.identicalCalls[key] >= limits.MaxIdenticalToolCalls {
		return r.limitError(LimitIdenticalToolCalls,
			"run sent the same message to agent %s %d times; loop detected", peer, r.identicalCalls[key])
	}
	r.identicalCalls[key]++
	r.usage.Steps++
	r.lastActive = t.now()
	return nil
}

// Keep starts the run if it is not active, and reports it when it ends even if
// it makes no governed request.
func (t *Tracker) Keep(id string) {
	r := t.Run(id)
	r.mu.Lock()
	r.kept = true
	r.mu.Unlock()
}

// Touch starts the run if it is not active, and defers its expiry.
func (t *Tracker) Touch(id string) {
	r := t.Run(id)
	now := t.now()
	r.mu.Lock()
	r.lastActive = now
	r.mu.Unlock()
}

// RecordUsage adds the tokens and cost of a completed model call to the run.
func (t *Tracker) RecordUsage(r *Run, tokens int64, cost money.Micros) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage.Tokens += tokens
	r.usage.Cost += cost
	r.lastActive = t.now()
}

func (t *Tracker) checkCommon(r *Run, l Limits) error {
	if r.stopReason != "" {
		return &StoppedError{RunID: r.id, Reason: r.stopReason}
	}
	if l.MaxDuration > 0 && t.now().Sub(r.started) >= l.MaxDuration {
		return r.limitError(LimitDuration, "run exceeded its maximum duration of %s", l.MaxDuration)
	}
	if l.MaxSteps > 0 && r.usage.Steps >= l.MaxSteps {
		return r.limitError(LimitSteps, "run reached its limit of %d steps", l.MaxSteps)
	}
	if l.MaxTokens > 0 && r.usage.Tokens >= l.MaxTokens {
		return r.limitError(LimitTokens, "run reached its limit of %d tokens", l.MaxTokens)
	}
	if l.MaxCost > 0 && r.usage.Cost >= l.MaxCost {
		return r.limitError(LimitCost, "run reached its cost limit of $%s", l.MaxCost)
	}
	return nil
}

func (r *Run) limitError(limit Limit, format string, args ...any) error {
	return &LimitError{RunID: r.id, Limit: limit, msg: fmt.Sprintf(format, args...)}
}

// Stop stops a run: its subsequent requests are rejected. Stopping a run that
// is not active starts it in the stopped state, so that requests that arrive
// later are rejected too. It returns false if the run was already stopped.
func (t *Tracker) Stop(id, reason string) bool {
	r := t.Run(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopReason != "" {
		return false
	}
	if reason == "" {
		reason = "stopped by request"
	}
	r.stopReason = reason
	return true
}

// StopReason returns why a run was stopped, or an empty string if it was not.
func (t *Tracker) StopReason(r *Run) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopReason
}

// Usage returns the usage of a run.
func (t *Tracker) Usage(r *Run) Usage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.usageLocked()
}

func (r *Run) usageLocked() Usage {
	u := r.usage
	u.Started, u.TraceParent, u.Kept = r.started, r.traceParent, r.kept
	return u
}

// SetTraceParent records the trace context of the request that started a run,
// starting the run if it is not active. The first trace context is kept.
func (t *Tracker) SetTraceParent(id, traceParent string) {
	r := t.Run(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.traceParent == "" {
		r.traceParent = traceParent
	}
}

// TraceParent returns the trace context of an active run, if any.
func (t *Tracker) TraceParent(id string) string {
	t.mu.Lock()
	r, ok := t.runs[id]
	t.mu.Unlock()
	if !ok {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.traceParent
}

// End removes a run from the tracker and returns its usage. It is used when a
// run is known to be complete, for example when a service request finishes.
func (t *Tracker) End(id string) (Usage, bool) {
	t.mu.Lock()
	r, ok := t.runs[id]
	delete(t.runs, id)
	t.mu.Unlock()
	if !ok {
		return Usage{}, false
	}
	return t.Usage(r), true
}

// Expire removes runs that have been inactive for longer than idle and
// returns their usage by run ID. Stopped runs are kept for at least the same
// period so that late requests are still rejected.
func (t *Tracker) Expire(idle time.Duration) map[string]Usage {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	expired := map[string]Usage{}
	for id, r := range t.runs {
		r.mu.Lock()
		inactive := now.Sub(r.lastActive) > idle
		usage := r.usageLocked()
		r.mu.Unlock()
		if inactive {
			delete(t.runs, id)
			expired[id] = usage
		}
	}
	return expired
}

// EndAll removes every run from the tracker and returns their usage by run
// ID. It is used when the process that made the runs ends.
func (t *Tracker) EndAll() map[string]Usage {
	t.mu.Lock()
	defer t.mu.Unlock()
	ended := make(map[string]Usage, len(t.runs))
	for id, r := range t.runs {
		r.mu.Lock()
		ended[id] = r.usageLocked()
		r.mu.Unlock()
	}
	clear(t.runs)
	return ended
}

// Len returns the number of tracked runs.
func (t *Tracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.runs)
}

// callKey identifies a call by what it is addressed to and its arguments. encoding/json sorts map
// keys, so equal arguments produce equal keys.
func callKey(server, tool string, args map[string]any) [sha256.Size]byte {
	encoded, err := json.Marshal(args)
	if err != nil {
		encoded = []byte(fmt.Sprint(args))
	}
	h := sha256.New()
	h.Write([]byte(server))
	h.Write([]byte{0})
	h.Write([]byte(tool))
	h.Write([]byte{0})
	h.Write(encoded)
	var key [sha256.Size]byte
	copy(key[:], h.Sum(nil))
	return key
}
