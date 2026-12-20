package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

const bypassReport = `{"kind":"Bypass","message":"a container of the pod runs as the sidecar's user 15337 and opened 1 socket(s) around the sidecar, the first tcp 10.244.0.27:41160 -> 10.96.0.10:443 ESTABLISHED",
	"sockets":[{"protocol":"tcp","local":"10.244.0.27:41160","remote":"10.96.0.10:443","state":"ESTABLISHED"}]}`

func postViolation(h http.Handler, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, ViolationsPath, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestViolationsHandlerQuarantinesTheAgent(t *testing.T) {
	ch, c := newHandler(t)
	recorder := events.NewFakeRecorder(10)
	h := &ViolationsHandler{Auth: ch.Auth, Pods: ch.Pods, Client: c, Recorder: recorder, Quarantine: true}
	reg := prometheus.NewRegistry()
	h.RegisterMetrics(reg)

	if w := postViolation(h, "agent", bypassReport); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent); err != nil {
		t.Fatal(err)
	}
	q := agent.Spec.Quarantine
	if q == nil || !strings.Contains(q.Reason, "pod triage-abc") || !strings.Contains(q.Reason, "10.96.0.10:443") {
		t.Errorf("quarantine = %+v", q)
	}
	select {
	case e := <-recorder.Events:
		if !strings.Contains(e, "Warning BypassDetected") || !strings.Contains(e, "triage-abc") {
			t.Errorf("event = %q", e)
		}
	default:
		t.Error("no event recorded")
	}
	if n := testutil.ToFloat64(h.reports.WithLabelValues("team-a", "triage")); n != 1 {
		t.Errorf("reports = %v", n)
	}

	// An existing quarantine and its reason are kept.
	agent.Spec.Quarantine.Reason = "investigating"
	if err := c.Update(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if w := postViolation(h, "agent", bypassReport); w.Code != http.StatusNoContent {
		t.Fatalf("second report: status = %d", w.Code)
	}
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent)
	if agent.Spec.Quarantine.Reason != "investigating" {
		t.Errorf("quarantine reason = %q", agent.Spec.Quarantine.Reason)
	}
}

func TestViolationsHandlerWithoutQuarantine(t *testing.T) {
	ch, c := newHandler(t)
	h := &ViolationsHandler{Auth: ch.Auth, Pods: ch.Pods, Client: c}
	if w := postViolation(h, "agent", bypassReport); w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	agent := &kapv1alpha1.Agent{}
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent)
	if agent.Spec.Quarantine != nil {
		t.Errorf("quarantined without the option: %+v", agent.Spec.Quarantine)
	}
}

func TestViolationsHandlerRejections(t *testing.T) {
	ch, c := newHandler(t)
	h := &ViolationsHandler{Auth: ch.Auth, Pods: ch.Pods, Client: c, Quarantine: true}
	for _, tt := range []struct {
		name   string
		token  string
		body   string
		status int
	}{
		{"unauthenticated", "", bypassReport, http.StatusUnauthorized},
		{"impostor pod", "impostor", bypassReport, http.StatusForbidden},
		{"ungoverned pod", "plain", bypassReport, http.StatusForbidden},
		{"malformed report", "agent", `[]`, http.StatusBadRequest},
		{"report without a kind", "agent", `{"message":"x"}`, http.StatusBadRequest},
		{"oversized report", "agent", `{"kind":"Bypass","message":"` + strings.Repeat("x", maxViolationBody) + `"}`, http.StatusBadRequest},
	} {
		if w := postViolation(h, tt.token, tt.body); w.Code != tt.status {
			t.Errorf("%s: status = %d, want %d", tt.name, w.Code, tt.status)
		}
	}
	req := httptest.NewRequest(http.MethodGet, ViolationsPath, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status = %d", w.Code)
	}
	agent := &kapv1alpha1.Agent{}
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "triage"}, agent)
	if agent.Spec.Quarantine != nil {
		t.Error("a rejected report quarantined the agent")
	}
}

func TestViolationSummaryIsBounded(t *testing.T) {
	s := violationSummary("p", &violation{Kind: "Bypass", Message: strings.Repeat("x", 4096)})
	if len(s) != maxQuarantineReason {
		t.Errorf("summary length = %d", len(s))
	}
	if s := violationSummary("p", &violation{Kind: "Bypass"}); s != "Traffic around the sidecar of pod p: Bypass" {
		t.Errorf("summary = %q", s)
	}
}
