package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/a2a"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

const (
	maxAgentCard = 1 << 20
	// maxReportedID bounds the IDs that other agents report and steps record.
	maxReportedID = 256
)

// serveAgent governs a request to the A2A server of another agent.
//
// Sending a message is authorized and counted against the limits of its run.
// Agent cards are relayed with their interfaces pointing at the proxy, and
// requests that read or manage existing tasks are relayed once the agent is
// known to be allowed to call the other one. Every relayed request carries a
// token that identifies the agent, the run and the chain of agent calls that
// the run belongs to.
func (p *Proxy) serveAgent(w http.ResponseWriter, r *http.Request) {
	start := p.now()
	s := p.cfg.Load()
	if s == nil {
		http.Error(w, "the data plane is not configured yet", http.StatusServiceUnavailable)
		return
	}
	name, path := r.PathValue("agent"), r.PathValue("path")
	if !staysBelow(path) {
		writeA2A(w, nil, http.StatusBadRequest, codeBadRequest, "the path must stay below the URL of the agent")
		return
	}
	var body []byte
	if r.Method == http.MethodPost {
		var err error
		if body, err = readBody(r, p.maxBody); err != nil {
			writeA2A(w, nil, http.StatusBadRequest, codeBadRequest, err.Error())
			return
		}
	}
	req, err := a2a.Parse(r.Method, path, body)
	switch {
	case errors.Is(err, a2a.ErrNotA2A):
		writeA2A(w, nil, http.StatusNotFound, codeBadRequest, err.Error())
		return
	case err != nil:
		writeA2A(w, req, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}

	peer, access := p.peerAccess(s, name)
	if req.Kind == a2a.KindSend {
		p.serveAgentCall(w, r, s, &agentExchange{peer: peer, req: req, body: body}, access, start)
		return
	}
	if !access.Allowed {
		writeA2A(w, req, http.StatusForbidden, codeDenied, access.Reason)
		return
	}
	x := &agentExchange{peer: peer, req: req, body: body}
	ref := p.resolveRun(r.Header, s)
	if !ref.ephemeral {
		x.run = ref.id
	}
	token, denial, err := p.peerUserToken(r.Context(), s, peer, ref)
	switch {
	case denial != nil:
		writeA2A(w, req, http.StatusForbidden, codeUserRequired, denial.Reason)
		return
	case err != nil:
		writeA2A(w, req, http.StatusServiceUnavailable, codeIdentityUnavailable, noPeerUserToken)
		return
	}
	x.userToken = token
	p.forwardAgent(w, r, x)
}

// noPeerUserToken is the answer to a request that failed because the identity
// provider could not be used.
const noPeerUserToken = "the platform could not obtain a token of the user for the call"

// peerAccess decides whether the agent may call another agent at all.
func (p *Proxy) peerAccess(s *config.Snapshot, name string) (*config.Peer, event.Decision) {
	peer := s.Peers[name]
	if peer == nil {
		// The policy names agents by namespace, which only a grant determines.
		peer = &config.Peer{Ref: policy.AgentRef{Namespace: s.Agent.Namespace, Name: name}}
		return peer, event.Decision{Source: policy.SourceCapability, Reason: fmt.Sprintf("agent %q is not granted to the agent", name)}
	}
	if d, denied := p.stateDenial(s); denied {
		return peer, d
	}
	if peer.URL == nil {
		return peer, event.Decision{Source: policy.SourceCapability,
			Reason: fmt.Sprintf("agent %q does not exist, does not serve A2A or does not admit calls from this agent", peer.Ref)}
	}
	return peer, event.Decision{Allowed: true}
}

// agentExchange carries the state of one relayed A2A request.
type agentExchange struct {
	peer *config.Peer
	req  *a2a.Request
	body []byte
	run  string
	// userToken is the token of the user on whose behalf the request is made, if
	// any.
	userToken string
	// step is set for calls. observer receives the response to one, and is set
	// by forwardAgent once it arrives.
	step     *event.Step
	observer *a2a.Observer
}

func (p *Proxy) serveAgentCall(w http.ResponseWriter, r *http.Request, s *config.Snapshot, x *agentExchange,
	access event.Decision, start time.Time) {
	step := p.newStep(s, event.KindAgentCall, start)
	step.Peer, step.Method, step.Stream = x.peer.Ref.String(), x.req.Method, x.req.Stream
	step.TaskID, step.ContextID = reportedID(x.req.TaskID), reportedID(x.req.ContextID)
	ref := p.resolveRun(r.Header, s)
	step.RunID, x.run, x.step = ref.id, ref.id, step
	if ref.ephemeral {
		defer p.EndRun(ref.id)
	}
	if message, err := json.Marshal(x.req.Message); err == nil && x.req.Message != nil {
		step.Request = capture(s, message)
	}
	defer p.emit(step, start)

	deny := func(d event.Decision) {
		step.Decision = d
		code := codeDenied
		switch d.Source {
		case policy.SourceLimit:
			code = codeLimitExceeded
		case policy.SourceUser:
			code = codeUserRequired
		}
		writeA2A(w, x.req, http.StatusForbidden, code, "The platform denied this call to another agent: "+d.Reason)
	}
	if !access.Allowed {
		deny(access)
		return
	}
	rn, done := p.tracker.Begin(ref.id)
	defer done()
	state := p.runState(rn)
	d := policy.Authorize(s.Capabilities, s.Policies, policy.Input{
		Agent: s.Agent,
		Run:   state,
		Request: policy.Request{
			Operation: kapv1alpha1.OperationAgentCall,
			Peer:      x.peer.Ref,
			Method:    x.req.Method,
			Message:   x.req.Message,
			Text:      x.req.Text,
		},
	})
	step.Decision = event.FromPolicy(d)
	if !d.Allowed {
		deny(step.Decision)
		return
	}
	if err := p.tracker.AdmitAgentCall(rn, step.Peer, x.req.Content(), state.Depth+1); err != nil {
		denial := limitDecision(err)
		denial.Matches = d.Matches
		deny(denial)
		return
	}
	token, denial, err := p.peerUserToken(r.Context(), s, x.peer, ref)
	switch {
	case denial != nil:
		denial.Matches = d.Matches
		deny(*denial)
		return
	case err != nil:
		step.StatusCode, step.Error = http.StatusServiceUnavailable, "token of the user unavailable: "+err.Error()
		writeA2A(w, x.req, http.StatusServiceUnavailable, codeIdentityUnavailable, noPeerUserToken)
		return
	}
	x.userToken = token

	p.forwardAgent(w, r, x)
	if x.observer == nil {
		return
	}
	out := x.observer.Outcome()
	if !out.Found {
		return
	}
	if out.TaskID != "" {
		step.TaskID, step.TaskState = reportedID(out.TaskID), reportedID(out.State)
	}
	if out.ContextID != "" {
		step.ContextID = reportedID(out.ContextID)
	}
	if len(out.Error) > 0 {
		step.Error = rpcErrorCode(out.Error)
		step.Response = capture(s, out.Error)
		return
	}
	step.Response = capture(s, out.Result)
}

// rpcErrorCode describes a JSON-RPC error without its message, which may
// repeat contents of the request.
func rpcErrorCode(raw json.RawMessage) string {
	var e struct {
		Code int `json:"code"`
	}
	_ = json.Unmarshal(raw, &e)
	return fmt.Sprintf("the agent answered with JSON-RPC error %d", e.Code)
}

func reportedID(id string) string {
	if len(id) > maxReportedID {
		return strings.ToValidUTF8(id[:maxReportedID], "")
	}
	return id
}

// errAgentCard reports an agent card that cannot be relayed.
var errAgentCard = errors.New("the agent card cannot be relayed")

func (p *Proxy) forwardAgent(w http.ResponseWriter, r *http.Request, x *agentExchange) {
	fail := func(w http.ResponseWriter, status int, code, message string, err error) {
		if x.step != nil {
			x.step.StatusCode, x.step.Error = status, err.Error()
		}
		writeA2A(w, x.req, status, code, message)
	}
	token, err := p.peerToken(r, x)
	if err != nil {
		p.log.Warn("no identity token for a call to another agent", "agent", x.peer.Ref.String(), "error", err)
		fail(w, http.StatusServiceUnavailable, codeIdentityUnavailable, "the platform could not obtain an identity token for the call",
			fmt.Errorf("identity token unavailable: %w", err))
		return
	}
	target := *x.peer.URL
	if extra := strings.TrimPrefix(r.PathValue("path"), "/"); extra != "" {
		target.Path = x.peer.URL.Path + "/" + extra
	}
	target.RawQuery = r.URL.RawQuery

	rp := &httputil.ReverseProxy{
		Transport: p.transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &target
			pr.Out.Host = target.Host
			// The agent may hold credentials of the other agent or of a user on
			// whose behalf it acts, so they are relayed.
			prepareRelay(pr.Out.Header)
			pr.Out.Header.Set(HeaderIdentity, token)
			if x.userToken != "" {
				setToken(pr.Out.Header, x.peer.Users.Header, x.userToken)
			}
			if x.step != nil {
				p.setTraceContext(pr.Out.Header, x.step)
			}
			replaceBody(pr.Out, x.body)
		},
		ModifyResponse: func(resp *http.Response) error {
			peerRun := resp.Header.Get(HeaderRunID)
			resp.Header.Del(HeaderRunID)
			if x.step != nil {
				x.step.StatusCode, x.step.PeerRun = resp.StatusCode, reportedID(peerRun)
			}
			if resp.StatusCode != http.StatusOK {
				return nil
			}
			switch {
			case x.req.Kind == a2a.KindCard:
				rw := &a2a.CardRewriter{Base: x.peer.URL, Proxy: "http://" + r.Host + "/a2a/" + x.peer.Ref.Name}
				return rewriteCard(resp, rw, x.req.RPC)
			case x.step != nil:
				x.observer = a2a.NewObserver(isEventStream(resp.Header))
				resp.Body = teeBody(resp.Body, x.observer)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			message := "the agent could not be reached"
			if errors.Is(err, errAgentCard) {
				message = err.Error()
			}
			fail(w, http.StatusBadGateway, codeUpstream, message, err)
		},
	}
	rp.ServeHTTP(w, r)
}

// peerToken returns the token that identifies the agent and the run of a
// request to another agent.
func (p *Proxy) peerToken(r *http.Request, x *agentExchange) (string, error) {
	if p.tokens == nil {
		return "", errors.New("identity tokens are not available without the platform server")
	}
	origin := p.delegation(x.run)
	d := identity.Delegation{Depth: origin.Depth + 1}
	// The chain of a run that is not known to belong to it starts anew, but
	// keeps the depth.
	if known, _ := p.inbound.origin(x.run); known != nil {
		d.Root = &identity.RunRef{Namespace: known.Root.Namespace, Agent: known.Root.Agent, Run: known.Root.Run}
	}
	return p.tokens.AgentToken(r.Context(), x.peer.Ref, x.run, d)
}

// setTraceContext makes the step the parent of the spans of the called agent,
// unless the agent propagates a trace context itself.
func (p *Proxy) setTraceContext(h http.Header, step *event.Step) {
	if _, ok := event.ParseTraceParent(h.Get("Traceparent")); ok {
		return
	}
	h.Del("Tracestate")
	run := event.RunRef{Namespace: step.Namespace, Agent: step.Agent, Run: step.RunID}
	h.Set("Traceparent", event.StepContext(run, p.tracker.TraceParent(step.RunID), step.ID).String())
}

func rewriteCard(resp *http.Response, rw *a2a.CardRewriter, rpc bool) error {
	card, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentCard+1))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	if len(card) > maxAgentCard {
		return fmt.Errorf("%w: it exceeds %d bytes", errAgentCard, maxAgentCard)
	}
	rewrite := rw.Rewrite
	if rpc {
		rewrite = rw.RewriteResult
	}
	if card, err = rewrite(card); err != nil {
		return fmt.Errorf("%w: %w", errAgentCard, err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(card))
	resp.ContentLength = int64(len(card))
	resp.Header.Set("Content-Length", fmt.Sprint(len(card)))
	return nil
}

// writeA2A answers an A2A request with an error of the platform. The request is
// nil if it was not understood.
func writeA2A(w http.ResponseWriter, req *a2a.Request, status int, code, message string) {
	w.Header().Set("X-Kap-Error", code)
	rpc := a2a.CodeDenied
	switch code {
	case codeBadRequest:
		rpc = a2a.CodeInvalidRequest
	case codeUpstream, codeIdentityUnavailable:
		rpc = a2a.CodeInternalError
	}
	a2a.WriteError(w, req, status, rpc, code, message)
}
