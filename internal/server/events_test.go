package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
)

type memoryRecorder struct {
	mu    sync.Mutex
	steps []event.Step
	err   error
}

func (m *memoryRecorder) Record(_ context.Context, steps []event.Step) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.steps = append(m.steps, steps...)
	return nil
}

func postEvents(h http.Handler, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, EventsPath, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func newEventsHandler(t *testing.T) (*EventsHandler, *memoryRecorder) {
	t.Helper()
	ch, _ := newHandler(t)
	rec := &memoryRecorder{}
	return &EventsHandler{Auth: ch.Auth, Pods: ch.Pods, Recorder: rec}, rec
}

func TestEventsHandlerAttributesEventsToTheCaller(t *testing.T) {
	h, rec := newEventsHandler(t)
	body := `[
		{"kind":"ModelCall","namespace":"team-b","agent":"spoofed","pod":"other","revision":"spoofed","runID":"r1","decision":{"allowed":true}},
		{"kind":"Unknown","runID":"r1"},
		{"kind":"RunEnded","runID":"r1","decision":{"allowed":true},"runUsage":{"steps":1}}
	]`
	w := postEvents(h, "agent", body)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	var resp map[string]int
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["accepted"] != 2 {
		t.Errorf("response = %v", resp)
	}
	if len(rec.steps) != 2 {
		t.Fatalf("recorded %d steps", len(rec.steps))
	}
	for _, s := range rec.steps {
		if s.Namespace != "team-a" || s.Agent != "triage" || s.Pod != "triage-abc" || s.Revision != "" {
			t.Errorf("step attributed to %s/%s revision %q pod %s", s.Namespace, s.Agent, s.Revision, s.Pod)
		}
	}
}

func TestEventsHandlerRecordsTheRevisionOfThePod(t *testing.T) {
	ch, c := newHandler(t)
	rec := &memoryRecorder{}
	h := &EventsHandler{Auth: ch.Auth, Pods: ch.Pods, Recorder: rec}
	pod := &corev1.Pod{}
	if err := c.Get(t.Context(), types.NamespacedName{Namespace: "team-a", Name: "triage-abc"}, pod); err != nil {
		t.Fatal(err)
	}
	pod.Labels[kapv1alpha1.LabelRevision] = "triage-2"
	if err := c.Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	body := `[{"kind":"ModelCall","revision":"triage-1","runID":"r1","decision":{"allowed":true}}]`
	if w := postEvents(h, "agent", body); w.Code != http.StatusAccepted || len(rec.steps) != 1 {
		t.Fatalf("status = %d %s, recorded %d steps", w.Code, w.Body, len(rec.steps))
	}
	if got := rec.steps[0].Revision; got != "triage-2" {
		t.Errorf("revision = %q, want that of the pod", got)
	}
}

func TestEventsHandlerRejections(t *testing.T) {
	h, rec := newEventsHandler(t)
	for _, tt := range []struct {
		name   string
		token  string
		body   string
		status int
	}{
		{"unauthenticated", "", `[]`, http.StatusUnauthorized},
		{"impostor pod", "impostor", `[]`, http.StatusForbidden},
		{"ungoverned pod", "plain", `[]`, http.StatusForbidden},
		{"malformed batch", "agent", `{"kind":"ModelCall"}`, http.StatusBadRequest},
		{"oversized batch", "agent", "[" + strings.Repeat(`{"kind":"Egress"},`, maxEventsPerRequest) + `{"kind":"Egress"}]`, http.StatusRequestEntityTooLarge},
	} {
		if w := postEvents(h, tt.token, tt.body); w.Code != tt.status {
			t.Errorf("%s: status = %d %s", tt.name, w.Code, w.Body)
		}
	}
	if len(rec.steps) != 0 {
		t.Errorf("rejected requests recorded %d steps", len(rec.steps))
	}

	req := httptest.NewRequest(http.MethodGet, EventsPath, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status = %d", w.Code)
	}

	rec.err = errors.New("storage unavailable")
	if w := postEvents(h, "agent", `[{"kind":"Egress"}]`); w.Code != http.StatusServiceUnavailable {
		t.Errorf("recorder failure: status = %d", w.Code)
	}
}

func TestRecordersStopAtFirstError(t *testing.T) {
	first, later := &memoryRecorder{}, &memoryRecorder{}
	steps := []event.Step{{Kind: event.KindEgress}}
	if err := (Recorders{first, later}).Record(context.Background(), steps); err != nil {
		t.Fatal(err)
	}
	if len(first.steps) != 1 || len(later.steps) != 1 {
		t.Error("events did not reach every recorder")
	}

	failing, skipped := &memoryRecorder{err: errors.New("down")}, &memoryRecorder{}
	if err := (Recorders{failing, skipped}).Record(context.Background(), steps); err == nil {
		t.Error("error of a recorder was lost")
	}
	if len(skipped.steps) != 0 {
		t.Error("a recorder after a failing one received the batch, which the sidecar will send again")
	}
}

func TestMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	now := time.Now()
	steps := []event.Step{
		{
			Time: now, Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", Provider: "openai", Model: "gpt",
			Decision: event.Decision{Allowed: true}, DurationMS: 1500,
			Usage: &event.Usage{InputTokens: 100, CachedInputTokens: 20, OutputTokens: 50, CostMicros: 2500},
		},
		{
			Time: now, Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", Provider: "openai", Model: "gpt",
			Decision: event.Decision{Allowed: true}, DurationMS: 500,
			Usage:    &event.Usage{InputTokens: 10, OutputTokens: 5, CostMicros: 500},
			Fallback: &event.Fallback{RequestedModel: "gpt-large", Budget: "team"},
		},
		{
			Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage", Server: "tickets", Tool: "close",
			Decision: event.Decision{Allowed: false, Source: "Policy"},
		},
		{
			Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage", Server: "tickets", Tool: "get",
			Decision: event.Decision{Allowed: true}, ToolResultErr: true, DurationMS: 20,
		},
		{
			Kind: event.KindEgress, Namespace: "team-a", Agent: "triage", Host: "example.com",
			Decision: event.Decision{Allowed: false, Source: "Capability"},
		},
		{
			Kind: event.KindModelCall, Namespace: "team-a", Agent: "triage", Provider: "openai", Model: "gpt",
			Decision: event.Decision{Allowed: true}, StatusCode: 503, DurationMS: 10,
		},
		{
			Kind: event.KindToolCall, Namespace: "team-a", Agent: "triage", Server: "tickets", Tool: "get",
			Decision: event.Decision{Allowed: true}, Error: "connection refused", DurationMS: 5,
		},
		{
			Kind: event.KindRunEnded, Namespace: "team-a", Agent: "triage",
			RunUsage: &event.RunUsage{Steps: 4, CostMicros: 3000},
		},
		{
			Kind: event.KindProcessExec, Namespace: "team-a", Agent: "triage", Decision: event.Decision{Allowed: true},
			Process: &event.Process{Binary: "/usr/bin/curl"},
		},
		{
			Kind: event.KindNetworkConnect, Namespace: "team-a", Agent: "triage", Host: "203.0.113.7", Port: 443,
			Decision: event.Decision{Allowed: true}, Process: &event.Process{Binary: "/usr/bin/curl"},
		},
	}
	if err := m.Record(context.Background(), steps); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		metric prometheus.Collector
		labels []string
		want   float64
	}{
		{m.steps, []string{"team-a", "triage", "ModelCall", "allowed"}, 3},
		{m.steps, []string{"team-a", "triage", "ToolCall", "denied"}, 1},
		{m.steps, []string{"team-a", "triage", "ToolCall", "allowed"}, 2},
		{m.steps, []string{"team-a", "triage", "Egress", "denied"}, 1},
		{m.denials, []string{"team-a", "triage", "ToolCall", "Policy"}, 1},
		{m.denials, []string{"team-a", "triage", "Egress", "Capability"}, 1},
		{m.tokens, []string{"team-a", "triage", "openai", "gpt", "input"}, 110},
		{m.tokens, []string{"team-a", "triage", "openai", "gpt", "cached_input"}, 20},
		{m.tokens, []string{"team-a", "triage", "openai", "gpt", "output"}, 55},
		{m.cost, []string{"team-a", "triage", "openai", "gpt"}, 0.003},
		{m.fallbacks, []string{"team-a", "triage", "openai", "gpt-large", "team"}, 1},
		{m.toolErrors, []string{"team-a", "triage", "tickets", "get"}, 1},
		{m.runs, []string{"team-a", "triage"}, 1},
		{m.stepErrors, []string{"team-a", "triage", "ModelCall"}, 1},
		{m.stepErrors, []string{"team-a", "triage", "ToolCall"}, 1},
		{m.runtime, []string{"team-a", "triage", "ProcessExec"}, 1},
		{m.runtime, []string{"team-a", "triage", "NetworkConnect"}, 1},
		{m.steps, []string{"team-a", "triage", "ProcessExec", "allowed"}, 0},
	} {
		vec, ok := tt.metric.(*prometheus.CounterVec)
		if !ok {
			t.Fatalf("unexpected collector %T", tt.metric)
		}
		got := testutil.ToFloat64(vec.WithLabelValues(tt.labels...))
		if diff := got - tt.want; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%v = %v, want %v", tt.labels, got, tt.want)
		}
	}
	if n := testutil.CollectAndCount(m.duration); n != 2 {
		t.Errorf("duration series = %d, want 2 (model and tool calls)", n)
	}
	if got := testutil.ToFloat64(m.eventsLatest.WithLabelValues("team-a", "triage")); got < float64(now.Unix()) {
		t.Errorf("last event timestamp = %v", got)
	}
	problems, err := testutil.GatherAndLint(reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("metric %s: %s", p.Metric, p.Text)
	}
}
