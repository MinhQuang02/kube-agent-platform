package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/llm"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/run"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

// serveModel governs a request to a model provider.
func (p *Proxy) serveModel(w http.ResponseWriter, r *http.Request) {
	start := p.now()
	s := p.cfg.Load()
	if s == nil {
		http.Error(w, "the data plane is not configured yet", http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("provider")
	step := p.newStep(s, event.KindModelCall, start)
	step.Provider = name
	ref := p.resolveRun(r.Header, s)
	step.RunID = ref.id
	if ref.ephemeral {
		defer p.EndRun(ref.id)
	}

	prov := s.Providers[name]
	if prov == nil {
		step.Decision = event.Decision{Source: policy.SourceCapability, Reason: fmt.Sprintf("model provider %q is not granted to the agent", name)}
		llm.WriteError(w, kapv1alpha1.ProviderTypeOpenAI, llm.ErrorDenied, step.Decision.Reason)
		p.emit(step, start)
		return
	}
	deny := func(kind llm.ErrorKind, d event.Decision) {
		step.Decision = d
		llm.WriteError(w, prov.Type, kind, d.Reason)
		p.emit(step, start)
	}

	ep, err := llm.ClassifyEndpoint(prov.Type, r.Method, "/"+r.PathValue("path"))
	if err != nil {
		deny(llm.ErrorBadRequest, event.Decision{Source: policy.SourceCapability, Reason: err.Error()})
		return
	}
	step.Endpoint = string(ep)
	body, err := readBody(r, p.maxBody)
	if err != nil {
		deny(llm.ErrorBadRequest, event.Decision{Reason: err.Error()})
		return
	}
	req, body, err := llm.PrepareRequest(prov.Type, ep, body)
	if err != nil {
		deny(llm.ErrorBadRequest, event.Decision{Reason: err.Error()})
		return
	}
	step.Model, step.Stream = req.Model, req.Stream
	step.Request = capture(s, body)

	if d, denied := p.stateDenial(s); denied {
		deny(llm.ErrorDenied, d)
		return
	}
	rn, done := p.tracker.Begin(ref.id)
	defer done()
	if ep == llm.EndpointListModels {
		if !s.Capabilities.GrantsProvider(prov.Name) {
			deny(llm.ErrorDenied, event.Decision{Source: policy.SourceCapability, Reason: fmt.Sprintf("model provider %q is not granted to the agent", prov.Name)})
			return
		}
		step.Decision = event.Decision{Allowed: true}
	} else {
		d := p.authorizeModel(s, rn, prov.Name, req.Model)
		if !d.Allowed {
			deny(llm.ErrorDenied, event.FromPolicy(d))
			return
		}
		step.Decision = event.FromPolicy(d)
	}
	if req.Billable() {
		if err := p.tracker.AdmitModelCall(rn); err != nil {
			deny(llm.ErrorLimitExceeded, limitDecision(err))
			return
		}
		if d, denied := p.admitBudgets(r.Context(), s); denied {
			deny(llm.ErrorBudgetExhausted, d)
			return
		}
	}
	if p.budgets != nil && req.Generates() {
		if model, budget := p.budgets.Fallback(prov.Name, req.Model); budget != "" {
			step.Model, step.Fallback = model, &event.Fallback{RequestedModel: req.Model, Budget: budget}
			// The agent needs the permission to call both models: a budget does not
			// extend what the agent may call.
			d := p.authorizeModel(s, rn, prov.Name, model)
			if !d.Allowed {
				d.Reason = fmt.Sprintf("budget %q replaces the model %q with %q: %s", budget, req.Model, model, d.Reason)
				deny(llm.ErrorDenied, event.FromPolicy(d))
				return
			}
			for _, m := range d.Matches {
				if !slices.Contains(step.Decision.Matches, m) {
					step.Decision.Matches = append(step.Decision.Matches, m)
				}
			}
			if body, err = llm.ReplaceModel(body, model); err != nil {
				deny(llm.ErrorBadRequest, event.Decision{Reason: err.Error()})
				return
			}
			req.Model = model
		}
	}

	var recorder *llm.UsageRecorder
	target := *prov.BaseURL
	target.Path = prov.BaseURL.Path + "/" + strings.TrimPrefix(r.PathValue("path"), "/")
	target.RawQuery = r.URL.RawQuery
	rp := &httputil.ReverseProxy{
		Transport: p.transport,
		// Event streams and responses of unknown length are flushed as they
		// arrive; other responses are written at once.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &target
			pr.Out.Host = target.Host
			prepareOutbound(pr.Out.Header)
			setProviderCredential(pr.Out.Header, prov)
			replaceBody(pr.Out, body)
		},
		ModifyResponse: func(resp *http.Response) error {
			step.StatusCode = resp.StatusCode
			switch {
			case ep == llm.EndpointListModels && resp.StatusCode == http.StatusOK:
				return filterModels(resp, s, prov.Name)
			case req.Billable():
				recorder = llm.NewUsageRecorder(prov.Type, req.Stream && isEventStream(resp.Header))
				resp.Body = teeBody(resp.Body, recorder)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			step.Error = err.Error()
			llm.WriteError(w, prov.Type, llm.ErrorUpstream, "the model provider could not be reached")
		},
	}
	rp.ServeHTTP(w, r)

	if recorder != nil {
		usage, _ := recorder.Finish()
		cost := prov.Pricing(req.Model).Cost(usage)
		p.tracker.RecordUsage(rn, usage.Total(), cost)
		if p.budgets != nil {
			p.budgets.Record(usage.Total(), cost)
		}
		step.Usage = &event.Usage{
			InputTokens:       usage.InputTokens,
			CachedInputTokens: usage.CachedInputTokens,
			CacheWriteTokens:  usage.CacheWriteTokens,
			OutputTokens:      usage.OutputTokens,
			CostMicros:        int64(cost),
		}
	}
	p.emit(step, start)
}

func (p *Proxy) authorizeModel(s *config.Snapshot, rn *run.Run, provider, model string) policy.Decision {
	return policy.Authorize(s.Capabilities, s.Policies, policy.Input{
		Agent:   s.Agent,
		Run:     p.runState(rn),
		Request: policy.Request{Operation: kapv1alpha1.OperationModelCall, Provider: provider, Model: model},
	})
}

func setProviderCredential(h http.Header, prov *config.Provider) {
	if prov.Credential == "" {
		return
	}
	switch prov.Type {
	case kapv1alpha1.ProviderTypeAnthropic:
		h.Set("X-Api-Key", prov.Credential)
	default:
		h.Set("Authorization", "Bearer "+prov.Credential)
	}
}

func filterModels(resp *http.Response, s *config.Snapshot, provider string) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	filtered, err := llm.FilterModelList(body, func(model string) bool {
		return s.Capabilities.GrantsModel(provider, model)
	})
	if err != nil {
		filtered = body
	}
	resp.Body = io.NopCloser(bytes.NewReader(filtered))
	resp.ContentLength = int64(len(filtered))
	resp.Header.Set("Content-Length", fmt.Sprint(len(filtered)))
	return nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

func teeBody(body io.ReadCloser, w io.Writer) io.ReadCloser {
	return readCloser{Reader: io.TeeReader(body, w), Closer: body}
}
