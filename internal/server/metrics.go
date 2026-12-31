package server

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

// Metrics derives Prometheus metrics from step events.
type Metrics struct {
	steps        *prometheus.CounterVec
	denials      *prometheus.CounterVec
	duration     *prometheus.HistogramVec
	tokens       *prometheus.CounterVec
	cost         *prometheus.CounterVec
	toolErrors   *prometheus.CounterVec
	stepErrors   *prometheus.CounterVec
	runs         *prometheus.CounterVec
	runCost      *prometheus.HistogramVec
	runSteps     *prometheus.HistogramVec
	eventsLatest *prometheus.GaugeVec
	runtime      *prometheus.CounterVec
	fallbacks    *prometheus.CounterVec
}

// NewMetrics creates the metrics and registers them.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	agent := []string{"namespace", "agent"}
	with := func(extra ...string) []string { return append(append([]string(nil), agent...), extra...) }
	m := &Metrics{
		steps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_steps_total",
			Help: "Governed requests of agents by kind and decision.",
		}, with("kind", "decision")),
		denials: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_denials_total",
			Help: "Denied requests of agents by kind and the layer that denied them.",
		}, with("kind", "source")),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kap_step_duration_seconds",
			Help:    "Duration of governed requests, including the upstream response.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
		}, with("kind")),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_model_tokens_total",
			Help: "Tokens used by model calls by provider, model and token type.",
		}, with("provider", "model", "type")),
		cost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_model_cost_dollars_total",
			Help: "Cost of model calls in US dollars by provider and model.",
		}, with("provider", "model")),
		fallbacks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_model_fallbacks_total",
			Help: "Model calls for which a budget replaced the requested model.",
		}, with("provider", "requested_model", "budget")),
		toolErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_tool_call_errors_total",
			Help: "Tool calls whose result reported an error.",
		}, with("server", "tool")),
		stepErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_step_errors_total",
			Help: "Allowed model, tool and agent calls that failed upstream with a server error or a connection failure.",
		}, with("kind")),
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_runs_completed_total",
			Help: "Completed runs that made at least one governed request.",
		}, agent),
		runCost: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kap_run_cost_dollars",
			Help:    "Cost of completed runs in US dollars.",
			Buckets: []float64{0.0001, 0.001, 0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 25},
		}, agent),
		runSteps: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kap_run_steps",
			Help:    "Number of steps of completed runs.",
			Buckets: prometheus.ExponentialBuckets(1, 2, 12),
		}, agent),
		eventsLatest: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kap_agent_last_event_timestamp_seconds",
			Help: "Time of the most recent step event of an agent.",
		}, agent),
		runtime: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kap_runtime_events_total",
			Help: "Runtime events observed in the containers of agents by kind.",
		}, with("kind")),
	}
	reg.MustRegister(m.steps, m.denials, m.duration, m.tokens, m.cost, m.fallbacks, m.toolErrors, m.stepErrors, m.runs, m.runCost,
		m.runSteps, m.eventsLatest, m.runtime)
	return m
}

// Record implements Recorder.
func (m *Metrics) Record(_ context.Context, steps []event.Step) error {
	for i := range steps {
		s := &steps[i]
		ns, agent := s.Namespace, s.Agent
		latest := s.Time
		if latest.IsZero() {
			latest = time.Now()
		}
		m.eventsLatest.WithLabelValues(ns, agent).Set(float64(latest.Unix()))

		if s.Kind.IsRuntime() {
			m.runtime.WithLabelValues(ns, agent, string(s.Kind)).Inc()
			continue
		}
		if s.Kind == event.KindRunEnded {
			if u := s.RunUsage; u != nil {
				m.runs.WithLabelValues(ns, agent).Inc()
				m.runCost.WithLabelValues(ns, agent).Observe(float64(u.CostMicros) / 1e6)
				m.runSteps.WithLabelValues(ns, agent).Observe(float64(u.Steps))
			}
			continue
		}

		kind := string(s.Kind)
		decision := "allowed"
		if !s.Decision.Allowed {
			decision = "denied"
			m.denials.WithLabelValues(ns, agent, kind, string(s.Decision.Source)).Inc()
		}
		m.steps.WithLabelValues(ns, agent, kind, decision).Inc()
		if s.Decision.Allowed && s.Kind != event.KindEgress {
			m.duration.WithLabelValues(ns, agent, kind).Observe(float64(s.DurationMS) / 1000)
			if s.StatusCode >= 500 || (s.StatusCode == 0 && s.Error != "") {
				m.stepErrors.WithLabelValues(ns, agent, kind).Inc()
			}
		}
		if u := s.Usage; u != nil {
			for typ, n := range map[string]int64{
				"input":        u.InputTokens,
				"cached_input": u.CachedInputTokens,
				"cache_write":  u.CacheWriteTokens,
				"output":       u.OutputTokens,
			} {
				if n > 0 {
					m.tokens.WithLabelValues(ns, agent, s.Provider, s.Model, typ).Add(float64(n))
				}
			}
			m.cost.WithLabelValues(ns, agent, s.Provider, s.Model).Add(float64(u.CostMicros) / 1e6)
		}
		if f := s.Fallback; f != nil && s.Decision.Allowed {
			m.fallbacks.WithLabelValues(ns, agent, s.Provider, f.RequestedModel, f.Budget).Inc()
		}
		if s.Kind == event.KindToolCall && s.ToolResultErr {
			m.toolErrors.WithLabelValues(ns, agent, s.Server, s.Tool).Inc()
		}
	}
	return nil
}
