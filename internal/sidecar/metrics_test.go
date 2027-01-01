package sidecar

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

func scrape(t *testing.T, s *Sidecar) map[string]*dto.MetricFamily {
	t.Helper()
	w := httptest.NewRecorder()
	s.adminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("%v in:\n%s", err, w.Body)
	}
	return families
}

func TestStepBufferMetrics(t *testing.T) {
	sink := newTestSink(t, httptest.NewTLSServer(http.NotFoundHandler()), ServerSinkOptions{BufferSize: 2})
	s, err := New(Options{Source: &FileSource{}, Sink: sink, StepBuffer: sink})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"r1", "r2", "r3"} {
		sink.Emit(step(run))
	}
	f := scrape(t, s)
	if got := f["kap_sidecar_buffered_steps"].GetMetric()[0].GetGauge().GetValue(); got != 2 {
		t.Errorf("buffered steps = %v, want 2", got)
	}
	if got := f["kap_sidecar_lost_steps_total"].GetMetric()[0].GetCounter().GetValue(); got != 1 {
		t.Errorf("lost steps = %v, want 1", got)
	}
}

func TestMetrics(t *testing.T) {
	s, err := New(Options{Source: &FileSource{}})
	if err != nil {
		t.Fatal(err)
	}
	if f := scrape(t, s); len(f) != 1 || f["kap_sidecar_build_info"].Metric[0].Label[0].GetValue() == "" {
		t.Errorf("metrics without a configuration = %v", f)
	}

	agent := kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage"},
		Spec:       kapv1alpha1.AgentSpec{Mode: kapv1alpha1.AgentModeService},
	}
	if err := s.apply(&config.Bundle{Version: "1", Agent: agent}); err != nil {
		t.Fatal(err)
	}
	if f := scrape(t, s); len(f) != 5 || f["kap_sidecar_max_runs"] != nil {
		t.Errorf("metrics of an agent without a limit = %v", f)
	}

	agent.Spec.Concurrency = &kapv1alpha1.ConcurrencySpec{MaxRunsPerPod: 1, MaxWait: &metav1.Duration{}}
	if err := s.apply(&config.Bundle{Version: "2", Agent: agent}); err != nil {
		t.Fatal(err)
	}
	var families map[string]*dto.MetricFamily
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		// The pod is busy with the request that is being served.
		w := httptest.NewRecorder()
		u := &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
		s.proxy.Inbound(u).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("status of a second request = %d", w.Code)
		}
		families = scrape(t, s)
	}))
	defer backend.Close()
	target, _ := url.Parse(backend.URL)
	s.proxy.Inbound(target).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	for name, want := range map[string]float64{
		"kap_sidecar_runs_in_progress": 1, "kap_sidecar_max_runs": 1, "kap_sidecar_waiting_requests": 0,
	} {
		if got := families[name].GetMetric()[0].GetGauge().GetValue(); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if got := families["kap_sidecar_request_wait_seconds"].GetMetric()[0].GetSummary().GetSampleCount(); got != 1 {
		t.Errorf("admitted requests = %d", got)
	}
	rejected := map[string]float64{}
	for _, m := range families["kap_sidecar_requests_rejected_total"].GetMetric() {
		rejected[m.Label[0].GetValue()] = m.GetCounter().GetValue()
	}
	if rejected["timeout"] != 0 || rejected["queue_full"] != 1 {
		t.Errorf("rejected requests = %v", rejected)
	}
}
