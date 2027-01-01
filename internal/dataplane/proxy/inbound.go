package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/a2a"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
	"github.com/MinhQuang02/kube-agent-platform/internal/identity"
	"github.com/MinhQuang02/kube-agent-platform/internal/oidc"
)

// Probe is an HTTP probe of a container of the pod.
type Probe struct {
	Port int `json:"port"`
	// Path is the path of the probe, including its query.
	Path string `json:"path"`
}

// inboundExchange carries the state of one inbound A2A request.
type inboundExchange struct {
	req      *a2a.Request
	observer *a2a.Observer
}

type inboundExchangeKey struct{}

// inboundHeaders are the headers, in canonical form, with which the platform
// describes a request to the agent.
var inboundHeaders = []string{HeaderRunID, HeaderCaller, HeaderUser, "Baggage"}

// Inbound returns a handler that relays inbound requests to the agent at
// target.
//
// For service agents each request is attributed to a run: the run named by the
// request's X-Kap-Run-Id header or kap.run.id baggage member, or otherwise a new
// run that ends when the response is complete. The run ID is passed to the
// agent in both forms, so that agents that propagate either attribute their
// outbound calls to the run, and returned to the caller in the X-Kap-Run-Id
// response header. The W3C trace context of the request that starts a run is
// recorded with its steps, so that the run's spans join the caller's trace.
//
// A request of another agent carries a token of the calling agent's sidecar. It
// always starts a run of its own, linked to the run that made the call, and the
// agent learns the caller from the X-Kap-Caller header. If the agent answers
// with an A2A task, the run continues until the task is finished.
//
// If the agent limits the runs that a pod works on, a request that would start
// another one waits, and is rejected with status 503 after the configured time.
// A2A requests that read the agent card or a task, or cancel one, do not wait.
//
// If the agent's users are authenticated, the run belongs to the user whose
// token the request carries, and the agent learns the user's subject from the
// X-Kap-User header.
func (p *Proxy) Inbound(target *url.URL) http.Handler {
	port, _ := strconv.Atoi(target.Port())
	rp := &httputil.ReverseProxy{
		Transport: p.inboundTransport,
		// Event streams and responses of unknown length are flushed as they
		// arrive; other responses are written at once.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			// The headers that a client lists in the Connection header are removed
			// before this function is called. It must not remove those with which
			// the platform describes the request.
			for _, name := range inboundHeaders {
				if values := pr.In.Header.Values(name); len(values) > 0 {
					pr.Out.Header[name] = slices.Clone(values)
				}
			}
			if x, _ := pr.In.Context().Value(inboundExchangeKey{}).(*inboundExchange); x != nil {
				// The response is observed, and must not be compressed.
				pr.Out.Header.Del("Accept-Encoding")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// The run ID header is reserved for the platform.
			resp.Header.Del(HeaderRunID)
			if x, _ := resp.Request.Context().Value(inboundExchangeKey{}).(*inboundExchange); x != nil && resp.StatusCode == http.StatusOK {
				x.observer = a2a.NewObserver(isEventStream(resp.Header))
				resp.Body = teeBody(resp.Body, x.observer)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			p.log.Debug("relaying inbound request failed", "error", err)
			// While a pod terminates, the sidecar outlives the agent. Closing the
			// connection makes the client's next request reach another pod.
			w.Header().Set("Connection", "close")
			http.Error(w, "the agent could not be reached", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get(HeaderIdentity)
		dropHeaders(r.Header, platformHeaders)
		if r.Method == http.MethodGet && p.probes[Probe{Port: port, Path: r.URL.RequestURI()}] {
			rp.ServeHTTP(w, r)
			return
		}
		s := p.cfg.Load()
		if s == nil {
			// Whether the agent accepts requests of users is not known yet.
			http.Error(w, "the data plane is not configured yet", http.StatusServiceUnavailable)
			return
		}
		if s.Agent.Mode != kapv1alpha1.AgentModeService {
			rp.ServeHTTP(w, r)
			return
		}
		origin, rejected := p.authenticateCaller(r, s, token)
		if rejected != nil {
			rejected.write(w)
			return
		}
		user, rejected := p.authenticateUser(r, s)
		if rejected != nil {
			rejected.write(w)
			return
		}
		if user != nil {
			r.Header.Set(HeaderUser, user.User.Subject)
		}
		if origin != nil {
			r.Header.Set(HeaderCaller, origin.Parent.Namespace+"/"+origin.Parent.Agent)
		}
		x, err := p.inboundA2A(r, s)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		id, req, rejected := p.beginInbound(r, x, origin, user)
		if rejected != nil {
			rejected.write(w)
			return
		}
		dropHeaders(r.Header, runHeaders)
		dropBaggage(r.Header, BaggageRunID)
		r.Header.Set(HeaderRunID, id)
		r.Header.Add("Baggage", BaggageRunID+"="+id)
		_, done := p.tracker.Begin(id)
		defer done()
		if tp := r.Header.Get("Traceparent"); tp != "" {
			if _, ok := event.ParseTraceParent(tp); ok {
				p.tracker.SetTraceParent(id, tp)
			}
		}
		if origin != nil && x != nil && x.req.Kind == a2a.KindSend {
			p.tracker.Keep(id)
		}
		if x != nil {
			r = r.WithContext(context.WithValue(r.Context(), inboundExchangeKey{}, x))
		}

		w.Header().Set(HeaderRunID, id)
		defer func() {
			if x != nil && x.observer != nil {
				p.observeTask(id, x.req, x.observer.Outcome())
			}
			if p.inbound.done(id, req.reads, p.now()) {
				p.EndRun(id)
			}
		}()
		rp.ServeHTTP(w, r)
	})
}

// rejection is the answer to an inbound request that is not relayed.
type rejection struct {
	status        int
	code, message string
	// challenge is the WWW-Authenticate header of the answer, if any.
	challenge string
	// elsewhere reports that another pod may accept the request.
	elsewhere bool
}

func (r *rejection) write(w http.ResponseWriter) {
	if r.challenge != "" {
		w.Header().Set("WWW-Authenticate", r.challenge)
	}
	if r.elsewhere {
		// Services balance connections, so the next request reaches another pod
		// only with a new one.
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Connection", "close")
	}
	writeA2A(w, nil, r.status, r.code, r.message)
}

// authenticateCaller returns the origin of the run that a request of another
// agent starts, or nil if the request does not come from an agent.
func (p *Proxy) authenticateCaller(r *http.Request, s *config.Snapshot, token string) (*event.Origin, *rejection) {
	if token == "" {
		if s.A2A != nil && s.A2A.AgentsOnly {
			return nil, &rejection{status: http.StatusForbidden, code: codeDenied, message: "the agent accepts calls of admitted agents only"}
		}
		return nil, nil
	}
	if p.callers == nil {
		return nil, &rejection{status: http.StatusServiceUnavailable, code: codeIdentityUnavailable, message: "the identity of the calling agent cannot be verified"}
	}
	claims, err := p.callers.Verify(r.Context(), token, identity.Subject(s.Agent.Namespace, s.Agent.Name))
	if err == nil && claims.Kap.Delegation == nil {
		// Tool servers receive tokens too, and choose their audience. Those
		// tokens do not entitle to call an agent.
		err = errors.New("the token was not issued for a call to an agent")
	}
	switch {
	case errors.Is(err, ErrVerification):
		p.log.Warn("the identity of a calling agent cannot be verified", "error", err)
		return nil, &rejection{status: http.StatusServiceUnavailable, code: codeIdentityUnavailable, message: "the identity of the calling agent cannot be verified"}
	case err != nil:
		p.log.Warn("rejected a call with an invalid identity", "error", err)
		return nil, &rejection{status: http.StatusForbidden, code: codeDenied, message: "the identity of the calling agent is not valid"}
	}
	c := &claims.Kap
	if !s.A2A.Admits(s.Agent.Namespace, c.Namespace, c.Agent) {
		return nil, &rejection{status: http.StatusForbidden, code: codeDenied,
			message: fmt.Sprintf("the agent does not admit calls from agent %s/%s", c.Namespace, c.Agent)}
	}
	parent := event.RunRef{Namespace: c.Namespace, Agent: c.Agent, Run: c.Run}
	origin := &event.Origin{Parent: parent, Root: parent, Depth: max(c.Delegation.Depth, 1)}
	if root := c.Delegation.Root; root != nil {
		origin.Root = event.RunRef{Namespace: root.Namespace, Agent: root.Agent, Run: root.Run}
	}
	return origin, nil
}

// InboundStats returns how the pod of a service agent is used.
func (p *Proxy) InboundStats() InboundStats { return p.inbound.stats() }

// AcceptsUnauthenticated reports whether the agent accepts inbound connections
// without the identity of a calling agent or a user, which only HTTP requests
// carry.
func (p *Proxy) AcceptsUnauthenticated() bool {
	s := p.cfg.Load()
	return s != nil && (s.A2A == nil || !s.A2A.AgentsOnly) && (s.Users == nil || !s.Users.Required)
}

// inboundA2A returns the exchange of an A2A request to an agent that serves the
// protocol, or nil for other requests, which the agent may serve as well. The
// result only serves the attribution of the request to a run.
func (p *Proxy) inboundA2A(r *http.Request, s *config.Snapshot) (*inboundExchange, error) {
	if s.A2A == nil {
		return nil, nil
	}
	var body []byte
	if r.Method == http.MethodPost && r.Body != nil {
		if r.ContentLength > p.maxBody || !strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
			return nil, nil
		}
		var err error
		if body, err = io.ReadAll(io.LimitReader(r.Body, p.maxBody+1)); err != nil {
			return nil, fmt.Errorf("reading request body: %w", err)
		}
		r.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(body), r.Body), Closer: r.Body}
		if int64(len(body)) > p.maxBody {
			return nil, nil
		}
	}
	if req, err := a2a.Parse(r.Method, r.URL.Path, body); err == nil {
		return &inboundExchange{req: req}, nil
	}
	return nil, nil
}

// beginInbound adds an inbound request to the runs in progress, as soon as the pod
// may work on its run, and returns the ID of the run.
func (p *Proxy) beginInbound(r *http.Request, x *inboundExchange, origin *event.Origin, user *oidc.Token) (string, inboundRequest, *rejection) {
	req := inboundRequest{origin: origin, user: user}
	if origin == nil {
		if req.run = r.Header.Get(HeaderRunID); req.run == "" {
			req.run = baggageValue(r.Header.Values("Baggage"), BaggageRunID)
		}
	}
	// The run is recorded and limited under the same ID.
	if req.run = event.BoundID(req.run); req.run == "" {
		req.run, req.minted = "run-"+randomID(), true
	}
	if x != nil {
		req.task = x.req.TaskID
		req.reads = x.req.Kind != a2a.KindSend
	}
	id, err := p.inbound.begin(r.Context(), req)
	switch {
	case err == nil:
		return id, req, nil
	case errors.Is(err, errOtherUser):
		p.log.Warn("rejected a request that names a run of another user", "run", req.run)
		return "", req, &rejection{status: http.StatusForbidden, code: codeDenied, message: err.Error()}
	default:
		// The pod works on as many runs as it may, or the client stopped waiting.
		p.log.Debug("rejected a request that would start another run", "error", err)
		return "", req, &rejection{status: http.StatusServiceUnavailable, code: codeBusy, message: errBusy.Error(), elsewhere: true}
	}
}

// observeTask keeps the run of an A2A task in progress until the task is
// finished.
func (p *Proxy) observeTask(run string, req *a2a.Request, out a2a.Outcome) {
	if out.TaskID == "" {
		return
	}
	working := !a2a.Interrupted(out.State)
	ended := ""
	switch {
	case a2a.Final(out.State):
		ended = p.inbound.closeTask(out.TaskID, p.now())
	case req.Kind == a2a.KindSend:
		ended = p.inbound.openTask(run, out.TaskID, working, p.now())
		p.tracker.Touch(run)
	default:
		if id := p.inbound.updateTask(out.TaskID, working); id != "" {
			p.tracker.Touch(id)
		}
	}
	if ended != "" {
		p.EndRun(ended)
	}
}

// EndRun ends a run and emits a RunEnded step if the run made any governed
// request, allowed or denied, or a call of another agent started it.
func (p *Proxy) EndRun(id string) {
	if usage, ok := p.tracker.End(id); ok {
		p.emitRunEnded(id, usage)
	}
}

// ExpireRuns ends runs that have been inactive for longer than idle.
func (p *Proxy) ExpireRuns(idle time.Duration) {
	expired := p.tracker.Expire(idle)
	// The final steps carry the origins and users of the runs, which are
	// forgotten afterwards.
	for id, usage := range expired {
		p.emitRunEnded(id, usage)
	}
	now := p.now()
	p.inbound.expire(slices.Collect(maps.Keys(expired)), now, now.Add(-idle))
}

// EndRuns ends every run.
func (p *Proxy) EndRuns() {
	for id, usage := range p.tracker.EndAll() {
		p.emitRunEnded(id, usage)
	}
}

func (p *Proxy) emitRunEnded(id string, usage run.Usage) {
	s := p.cfg.Load()
	if s == nil || (usage.Requests == 0 && !usage.Kept) {
		return
	}
	now := p.now()
	step := p.newStep(s, event.KindRunEnded, now)
	step.RunID = id
	step.TraceParent = usage.TraceParent
	step.Decision = event.Decision{Allowed: true}
	step.RunUsage = &event.RunUsage{
		Steps: usage.Steps, ToolCalls: usage.ToolCalls, Tokens: usage.Tokens, CostMicros: int64(usage.Cost),
		StartedAt: usage.Started,
	}
	p.emit(step, now)
}
