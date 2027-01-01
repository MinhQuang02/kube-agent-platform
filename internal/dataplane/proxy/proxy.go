// Package proxy implements the HTTP handlers of the sidecar that govern model
// calls, tool calls and calls to other agents, and that attribute inbound
// requests to runs.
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
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/task"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const (
	// HeaderRunID lets agents attribute a request to a run explicitly.
	HeaderRunID = "X-Kap-Run-Id"
	// BaggageRunID is the W3C baggage member that carries the run ID.
	BaggageRunID = "kap.run.id"
	// HeaderIdentity carries the identity token of a calling agent from its
	// sidecar to the sidecar of the called agent.
	HeaderIdentity = "X-Kap-Identity"
	// HeaderCaller tells an agent which agent calls it, as <namespace>/<name>.
	HeaderCaller = "X-Kap-Caller"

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
	// servers and other agents. Without it, calls to other agents and requests
	// to tool servers that receive identity tokens fail.
	IdentityTokens IdentityTokens
	// Callers verifies the identity tokens of calling agents. Without it,
	// inbound requests that carry one are rejected.
	Callers CallerVerifier
	// Probes are the HTTP probes of the pod's containers, which are relayed to
	// the agent without attribution or authentication.
	Probes []Probe
	// Users verifies and exchanges the tokens of the agent's users. Without it,
	// inbound requests that carry one are rejected.
	Users UserTokens
	// Approvals obtains the approval of tool calls that RequireApproval
	// rules hold. Without it, such calls are denied.
	Approvals Approvals
	// Tasks obtains the task of a Task agent's pod. Without it, the task endpoint
	// responds that there is none.
	Tasks Tasks
}

// IdentityTokens obtains identity tokens for tool servers and other agents.
type IdentityTokens interface {
	// Token returns a token for a tool server and a run, which is empty for
	// requests outside any run.
	Token(ctx context.Context, server, run string) (string, error)
	// AgentToken returns a token for a call to another agent. The run is empty
	// for requests outside any run.
	AgentToken(ctx context.Context, peer policy.AgentRef, run string, d identity.Delegation) (string, error)
}

// CallerVerifier verifies the identity tokens of calling agents.
type CallerVerifier interface {
	// Verify returns the claims of a token issued for the audience. The error
	// wraps ErrVerification if the token was not checked.
	Verify(ctx context.Context, token, audience string) (*identity.Claims, error)
}

// ErrVerification reports that a token could not be checked, as opposed to an
// invalid token.
var ErrVerification = errors.New("identity tokens cannot be verified")

// Budgets enforces AgentBudgets on model calls.
type Budgets interface {
	Update(budgets []budget.Budget)
	Admit(ctx context.Context) *budget.Denial
	// Fallback returns the model to call instead of a requested one, and the budget
	// that replaces it, which is empty if the model is not replaced.
	Fallback(provider, model string) (replacement, budget string)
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
	callers   CallerVerifier
	users     UserTokens
	probes    map[Probe]bool
	approvals Approvals
	tasks     Tasks
	now       func() time.Time

	cfg              atomic.Pointer[config.Snapshot]
	lockdown         atomic.Pointer[string]
	assigned         atomic.Pointer[task.Assignment]
	tracker          *run.Tracker
	inbound          inboundRuns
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
		callers:   o.Callers,
		users:     o.Users,
		probes:    make(map[Probe]bool, len(o.Probes)),
		approvals: o.Approvals,
		tasks:     o.Tasks,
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
		p.activeRun = p.inbound.single
	}
	for _, probe := range o.Probes {
		p.probes[probe] = true
	}
	p.tracker.SetServing(p.inbound.serving)
	inbound := http.DefaultTransport.(*http.Transport).Clone()
	inbound.Proxy = nil
	p.inboundTransport = inbound
	return p
}

// Update replaces the enforced configuration.
func (p *Proxy) Update(s *config.Snapshot) {
	p.tracker.SetLimits(s.Limits)
	root := ""
	if podIsRun(s) {
		root = p.id.PodUID
	}
	p.tracker.SetRoot(root)
	if c := s.Concurrency; c != nil {
		p.inbound.setLimit(int(c.MaxRunsPerPod), c.MaxWaitOrDefault())
	} else {
		p.inbound.setLimit(0, 0)
	}
	for id, reason := range s.StoppedRuns {
		p.tracker.Stop(id, reason)
	}
	if p.budgets != nil {
		budgets := make([]budget.Budget, len(s.Budgets))
		for i, b := range s.Budgets {
			budgets[i] = budget.Budget{Name: b.Name, Enforce: b.Enforce, Fallback: b.Fallback}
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
//	/a2a/{agent}[/{path...}]   A2A server of another agent
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/llm/{provider}/{path...}", p.serveModel)
	mux.HandleFunc("/mcp/{server}", p.serveTool)
	mux.HandleFunc("/mcp/{server}/{path...}", p.serveTool)
	mux.HandleFunc("/a2a/{agent}", p.serveAgent)
	mux.HandleFunc("/a2a/{agent}/{path...}", p.serveAgent)
	mux.HandleFunc(task.Path, p.serveTask)
	return mux
}

// runRef identifies the run a request belongs to. Ephemeral runs consist of a
// single request and end with it.
type runRef struct {
	id        string
	ephemeral bool
	// named reports whether the request names the run, as opposed to an
	// attribution by circumstances.
	named bool
}

// podIsRun reports whether each pod of the agent is one run: an execution of a
// task or scheduled agent.
func podIsRun(s *config.Snapshot) bool {
	return s.Agent.Mode == kapv1alpha1.AgentModeTask || s.Agent.Mode == kapv1alpha1.AgentModeScheduled
}

// resolveRun attributes a request to a run: by explicit header or baggage, by
// the single active inbound request, by the pod for task and scheduled agents,
// and otherwise to a run of its own.
func (p *Proxy) resolveRun(h http.Header, s *config.Snapshot) runRef {
	if id := h.Get(HeaderRunID); id != "" {
		return runRef{id: event.BoundID(id), named: true}
	}
	if id := baggageValue(h.Values("Baggage"), BaggageRunID); id != "" {
		return runRef{id: event.BoundID(id), named: true}
	}
	if p.activeRun != nil {
		if id := p.activeRun(); id != "" {
			return runRef{id: id}
		}
	}
	if podIsRun(s) {
		return runRef{id: p.id.PodUID}
	}
	return runRef{id: "req-" + randomID(), ephemeral: true}
}

// delegation returns the chain of agent calls that policies and limits assume
// for a run, or a zero origin if no agent call led to it. A run that no
// inbound request is known to have started may continue any of the runs in
// progress, so the longest of their chains applies to it.
func (p *Proxy) delegation(run string) event.Origin {
	origin, known := p.inbound.origin(run)
	if !known {
		origin = p.inbound.deepest()
	}
	if origin == nil {
		return event.Origin{}
	}
	return *origin
}

// runState returns the state of a run for policy evaluation. The run is nil
// for requests outside any run.
func (p *Proxy) runState(rn *run.Run) policy.Run {
	var state policy.Run
	if rn != nil {
		state = p.tracker.Snapshot(rn)
	}
	d := p.delegation(state.ID)
	state.Depth = d.Depth
	state.Caller = policy.AgentRef{Namespace: d.Parent.Namespace, Name: d.Parent.Agent}
	state.User = policyUser(p.inbound.user(state.ID))
	return state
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
		step.Origin, _ = p.inbound.origin(step.RunID)
		step.User = eventUser(p.inbound.user(step.RunID))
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
	dropHeaders(h, agentCredentials)
	prepareRelay(h)
}

// prepareRelay is prepareOutbound for servers that receive the credentials of
// the agent.
func prepareRelay(h http.Header) {
	dropHeaders(h, unrelayedHeaders)
	dropBaggage(h, BaggageRunID)
}

var (
	agentCredentials = headerSet("Authorization", "X-Api-Key", "Api-Key", "Cookie", "Proxy-Authorization")
	platformHeaders  = headerSet(HeaderIdentity, HeaderCaller, HeaderUser)
	runHeaders       = headerSet(HeaderRunID)
	unrelayedHeaders = headerSet(HeaderRunID, HeaderIdentity, HeaderCaller, HeaderUser, "Accept-Encoding", "Content-Encoding",
		"X-Http-Method-Override", "X-Http-Method", "X-Method-Override", "Connection", "Upgrade", "Http2-Settings")
)

func headerSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[http.CanonicalHeaderKey(n)] = true
	}
	return set
}

// dropHeaders removes headers, including their spellings with underscores,
// which servers that pass headers in environment variables do not tell from
// those with dashes.
func dropHeaders(h http.Header, names map[string]bool) {
	for k := range h {
		if names[canonicalHeader(k)] {
			delete(h, k)
		}
	}
}

func canonicalHeader(name string) string {
	return http.CanonicalHeaderKey(strings.ReplaceAll(name, "_", "-"))
}

// sameHeader reports whether servers may not tell the names apart.
func sameHeader(a, b string) bool { return canonicalHeader(a) == canonicalHeader(b) }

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

// dropBaggage removes a member from W3C baggage headers.
func dropBaggage(h http.Header, key string) {
	headers := h.Values("Baggage")
	if baggageValue(headers, key) == "" {
		return
	}
	var kept []string
	for _, header := range headers {
		for member := range strings.SplitSeq(header, ",") {
			if k, _, _ := strings.Cut(member, "="); strings.TrimSpace(k) != key && strings.TrimSpace(member) != "" {
				kept = append(kept, strings.TrimSpace(member))
			}
		}
	}
	h.Del("Baggage")
	if len(kept) > 0 {
		h.Set("Baggage", strings.Join(kept, ","))
	}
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
