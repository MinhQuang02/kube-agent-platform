// Package proxy implements the HTTP handlers of the sidecar that govern model
// calls and tool calls of an agent.
package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/budget"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const (
	// HeaderRunID lets agents attribute a request to a run explicitly.
	HeaderRunID = "X-Kap-Run-Id"
	// BaggageRunID is the W3C baggage member that carries the run ID.
	BaggageRunID = "kap.run.id"

	defaultMaxRequestBody = 32 << 20
	maxCapturedPayload    = 64 << 10
)

// Identity identifies the pod the sidecar runs in.
type Identity struct {
	Namespace string
	Pod       string
	PodUID    string
}

// Options configure a Proxy.
type Options struct {
	Identity Identity
	// Sink receives a step event for every governed request.
	Sink event.Sink
	// Transport is used for upstream requests. Defaults to a clone of
	// http.DefaultTransport.
	Transport http.RoundTripper
	Logger    *slog.Logger
	// MaxRequestBody limits the size of request bodies. Defaults to 32 MiB.
	MaxRequestBody int64
	// ActiveRun returns the run of the inbound requests being served, if they
	// all belong to one run. It attributes requests of service agents that do
	// not propagate the run ID. Defaults to the runs of requests relayed by
	// Inbound.
	ActiveRun func() string
	// Budgets enforces the agent's AgentBudgets. Without it, model calls of
	// agents with enforced budgets are denied.
	Budgets Budgets
	// IdentityTokens obtains the tokens that identify the agent to tool
	// servers. Without it, requests to tool servers that receive identity
	// tokens fail.
	IdentityTokens IdentityTokens
	// Approvals obtains the approval of tool calls that RequireApproval
	// rules hold. Without it, such calls are denied.
	Approvals Approvals
}

// IdentityTokens obtains identity tokens for tool servers.
type IdentityTokens interface {
	// Token returns a token for a tool server and a run, which is empty for
	// requests outside any run.
	Token(ctx context.Context, server, run string) (string, error)
}

// Budgets enforces AgentBudgets on model calls.
type Budgets interface {
	Update(budgets []budget.Budget)
	Admit(ctx context.Context) *budget.Denial
	Record(tokens int64, cost money.Micros)
}

// Proxy governs the model and tool traffic of an agent.
type Proxy struct {
	id        Identity
	sink      event.Sink
	transport http.RoundTripper
	log       *slog.Logger
	maxBody   int64
	activeRun func() string
	budgets   Budgets
	tokens    IdentityTokens
	approvals Approvals
	now       func() time.Time

	cfg              atomic.Pointer[config.Snapshot]
	lockdown         atomic.Pointer[string]
	tracker          *run.Tracker
	inflight         inflight
	inboundTransport http.RoundTripper
}

// New returns a proxy. It rejects requests until Update provides a configuration.
func New(o Options) *Proxy {
	p := &Proxy{
		id:        o.Identity,
		sink:      o.Sink,
		transport: o.Transport,
		log:       o.Logger,
		maxBody:   o.MaxRequestBody,
		activeRun: o.ActiveRun,
		budgets:   o.Budgets,
		tokens:    o.IdentityTokens,
		approvals: o.Approvals,
		now:       time.Now,
		tracker:   run.NewTracker(run.Limits{}),
	}
	if p.sink == nil {
		p.sink = event.SinkFunc(func(event.Step) {})
	}
	if p.transport == nil {
		p.transport = http.DefaultTransport.(*http.Transport).Clone()
	}
	if p.log == nil {
		p.log = slog.Default()
	}
	if p.maxBody <= 0 {
		p.maxBody = defaultMaxRequestBody
	}
	if p.activeRun == nil {
		p.activeRun = p.inflight.single
	}
	inbound := http.DefaultTransport.(*http.Transport).Clone()
	inbound.Proxy = nil
	p.inboundTransport = inbound
	return p
}

// Update replaces the enforced configuration.
func (p *Proxy) Update(s *config.Snapshot) {
	p.tracker.SetLimits(s.Limits)
	for id, reason := range s.StoppedRuns {
		p.tracker.Stop(id, reason)
	}
	if p.budgets != nil {
		budgets := make([]budget.Budget, len(s.Budgets))
		for i, b := range s.Budgets {
			budgets[i] = budget.Budget{Name: b.Name, Enforce: b.Enforce}
		}
		p.budgets.Update(budgets)
	}
	p.cfg.Store(s)
}

// admitBudgets checks the agent's enforced budgets before a model call.
func (p *Proxy) admitBudgets(ctx context.Context, s *config.Snapshot) (event.Decision, bool) {
	if p.budgets == nil {
		for _, b := range s.Budgets {
			if b.Enforce {
				return event.Decision{Source: policy.SourceBudget, Budget: b.Name,
					Reason: fmt.Sprintf("budget %q cannot be enforced without the platform server", b.Name)}, true
			}
		}
		return event.Decision{}, false
	}
	if d := p.budgets.Admit(ctx); d != nil {
		return event.Decision{Source: policy.SourceBudget, Budget: d.Budget, Reason: d.Reason}, true
	}
	return event.Decision{}, false
}

// Config returns the enforced configuration, or nil before the first update.
func (p *Proxy) Config() *config.Snapshot { return p.cfg.Load() }

// Tracker returns the run tracker.
func (p *Proxy) Tracker() *run.Tracker { return p.tracker }

// Handler returns the handler of the explicit proxy endpoints:
//
//	/llm/{provider}/{path...}  model API of a ModelProvider
//	/mcp/{server}[/{path...}]  MCP endpoint of a ToolServer
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/llm/{provider}/{path...}", p.serveModel)
	mux.HandleFunc("/mcp/{server}", p.serveTool)
	mux.HandleFunc("/mcp/{server}/{path...}", p.serveTool)
	return mux
}

// runRef identifies the run a request belongs to. Ephemeral runs consist of a
// single request and end with it.
type runRef struct {
	id        string
	ephemeral bool
}

// resolveRun attributes a request to a run: by explicit header or baggage, by
// the single active inbound request, by the pod for task and scheduled agents,
// and otherwise to a run of its own.
func (p *Proxy) resolveRun(h http.Header, s *config.Snapshot) runRef {
	if id := h.Get(HeaderRunID); id != "" {
		return runRef{id: id}
	}
	if id := baggageValue(h.Values("Baggage"), BaggageRunID); id != "" {
		return runRef{id: id}
	}
	if p.activeRun != nil {
		if id := p.activeRun(); id != "" {
			return runRef{id: id}
		}
	}
	if s.Agent.Mode == kapv1alpha1.AgentModeTask || s.Agent.Mode == kapv1alpha1.AgentModeScheduled {
		return runRef{id: p.id.PodUID}
	}
	return runRef{id: "req-" + randomID(), ephemeral: true}
}

func (p *Proxy) newStep(s *config.Snapshot, kind event.Kind, start time.Time) *event.Step {
	return &event.Step{
		ID:        randomID(),
		Time:      start,
		Kind:      kind,
		Namespace: s.Agent.Namespace,
		Agent:     s.Agent.Name,
		Mode:      s.Agent.Mode,
		Pod:       p.id.Pod,
	}
}

func (p *Proxy) emit(step *event.Step, start time.Time) {
	step.DurationMS = p.now().Sub(start).Milliseconds()
	if step.RunID != "" {
		if step.TraceParent == "" {
			step.TraceParent = p.tracker.TraceParent(step.RunID)
		}
		if step.Kind != event.KindRunEnded {
			p.tracker.Observe(step.RunID)
		}
	}
	p.sink.Emit(*step)
}

// Lockdown denies every further request of the pod, until the sidecar
// restarts. The first reason is kept.
func (p *Proxy) Lockdown(reason string) {
	p.lockdown.CompareAndSwap(nil, &reason)
}

// LockdownReason returns the reason of a lockdown, or "" without one.
func (p *Proxy) LockdownReason() string {
	if r := p.lockdown.Load(); r != nil {
		return *r
	}
	return ""
}

// stateDenial returns a denial if the agent may not issue requests.
func (p *Proxy) stateDenial(s *config.Snapshot) (event.Decision, bool) {
	if r := p.lockdown.Load(); r != nil {
		return event.Decision{Source: policy.SourceAgentState, Reason: "the pod is locked down: " + *r}, true
	}
	switch {
	case s.Quarantined:
		return event.Decision{Source: policy.SourceAgentState, Reason: "agent is quarantined"}, true
	case s.Suspended:
		return event.Decision{Source: policy.SourceAgentState, Reason: "agent is suspended"}, true
	}
	return event.Decision{}, false
}

// limitDecision converts a run rejection into a decision.
func limitDecision(err error) event.Decision {
	d := event.Decision{Source: policy.SourceLimit, Reason: err.Error()}
	var le *run.LimitError
	if errors.As(err, &le) {
		d.Limit = string(le.Limit)
	}
	return d
}

func readBody(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading request body: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	return body, nil
}

// prepareOutbound removes headers that must not reach upstream servers: the
// agent's own credentials, which are replaced by the platform's, the
// platform's run header, headers with which a server would read the request
// differently than the sidecar did, and requests to switch the protocol, which
// would turn the connection into a tunnel for requests that the sidecar does
// not see.
func prepareOutbound(h http.Header) {
	for _, k := range []string{"Authorization", "X-Api-Key", "Api-Key", "Cookie", "Proxy-Authorization", HeaderRunID, "Accept-Encoding",
		"Content-Encoding", "X-Http-Method-Override", "X-Http-Method", "X-Method-Override",
		"Connection", "Upgrade", "Http2-Settings"} {
		h.Del(k)
	}
}

// staysBelow reports whether a path appended to an upstream base URL stays
// below it. The server would otherwise resolve dot segments, and agents could
// reach other endpoints of its host with the platform's credential. Some
// servers take backslashes for slashes and ignore parameters after semicolons.
func staysBelow(path string) bool {
	for segment := range strings.FieldsFuncSeq(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		name, _, _ := strings.Cut(segment, ";")
		if name == "." || name == ".." {
			return false
		}
	}
	return true
}

func replaceBody(req *http.Request, body []byte) {
	if len(body) == 0 {
		req.Body, req.ContentLength, req.GetBody = http.NoBody, 0, nil
		req.Header.Del("Content-Length")
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Del("Content-Length")
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
}

func capture(s *config.Snapshot, payload []byte) []byte {
	if s.PayloadCapture != kapv1alpha1.PayloadCaptureFull || len(payload) == 0 {
		return nil
	}
	if len(payload) > maxCapturedPayload {
		return nil
	}
	if !jsonLike(payload) {
		return nil
	}
	return append([]byte(nil), payload...)
}

func jsonLike(b []byte) bool {
	t := bytes.TrimSpace(b)
	return len(t) > 0 && (t[0] == '{' || t[0] == '[')
}

func isEventStream(h http.Header) bool {
	return strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream")
}

func randomID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// baggageValue returns the value of a member of W3C baggage headers.
func baggageValue(headers []string, key string) string {
	for _, h := range headers {
		for member := range strings.SplitSeq(h, ",") {
			kv, _, _ := strings.Cut(member, ";")
			k, v, ok := strings.Cut(kv, "=")
			if ok && strings.TrimSpace(k) == key {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}
