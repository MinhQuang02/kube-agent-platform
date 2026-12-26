package proxy

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
)

// inflight counts the inbound requests being served per run.
type inflight struct {
	mu   sync.Mutex
	runs map[string]int
}

func (f *inflight) add(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runs == nil {
		f.runs = map[string]int{}
	}
	f.runs[id]++
}

func (f *inflight) done(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runs[id]--; f.runs[id] <= 0 {
		delete(f.runs, id)
	}
}

// single returns the run of the inbound requests in flight if they all belong
// to the same run, and an empty string otherwise.
func (f *inflight) single() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) != 1 {
		return ""
	}
	for id := range f.runs {
		return id
	}
	return ""
}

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
func (p *Proxy) Inbound(target *url.URL) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport: p.inboundTransport,
		// Event streams and responses of unknown length are flushed as they
		// arrive; other responses are written at once.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
		// The run ID header is reserved for the platform.
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(HeaderRunID)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			p.log.Debug("relaying inbound request failed", "error", err)
			http.Error(w, "the agent could not be reached", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := p.cfg.Load()
		if s == nil || s.Agent.Mode != kapv1alpha1.AgentModeService {
			rp.ServeHTTP(w, r)
			return
		}
		id := r.Header.Get(HeaderRunID)
		fromBaggage := false
		if id == "" {
			id = baggageValue(r.Header.Values("Baggage"), BaggageRunID)
			fromBaggage = id != ""
		}
		minted := id == ""
		if minted {
			id = "run-" + randomID()
		}
		r.Header.Set(HeaderRunID, id)
		if !fromBaggage {
			r.Header.Add("Baggage", BaggageRunID+"="+id)
		}
		if tp := r.Header.Get("Traceparent"); tp != "" {
			if _, ok := event.ParseTraceParent(tp); ok {
				p.tracker.SetTraceParent(id, tp)
			}
		}

		w.Header().Set(HeaderRunID, id)

		p.inflight.add(id)
		defer func() {
			p.inflight.done(id)
			if minted {
				p.EndRun(id)
			}
		}()
		rp.ServeHTTP(w, r)
	})
}

// EndRun ends a run and emits a RunEnded step if the run made any governed
// request, allowed or denied.
func (p *Proxy) EndRun(id string) {
	if usage, ok := p.tracker.End(id); ok {
		p.emitRunEnded(id, usage)
	}
}

// ExpireRuns ends runs that have been inactive for longer than idle.
func (p *Proxy) ExpireRuns(idle time.Duration) {
	for id, usage := range p.tracker.Expire(idle) {
		p.emitRunEnded(id, usage)
	}
}

// EndRuns ends every run.
func (p *Proxy) EndRuns() {
	for id, usage := range p.tracker.EndAll() {
		p.emitRunEnded(id, usage)
	}
}

func (p *Proxy) emitRunEnded(id string, usage run.Usage) {
	s := p.cfg.Load()
	if s == nil || usage.Requests == 0 {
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
