package server

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/event"
	"github.com/MinhQuang02/kube-agent-platform/internal/redact"
)

func TestRedactingRecorder(t *testing.T) {
	ctx := context.Background()
	agent := &kapv1beta1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage"}, Spec: kapv1beta1.AgentSpec{
		Observability: &kapv1beta1.ObservabilitySpec{RedactPatterns: []string{`\bemp-\d+\b`}}}}
	plain := &kapv1beta1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "plain"}}
	var unavailable error
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(agent, plain).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if unavailable != nil {
				return unavailable
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	platform, err := redact.New(`\bcust-\d+\b`)
	if err != nil {
		t.Fatal(err)
	}
	next := &memoryRecorder{}
	r := &RedactingRecorder{Next: next, Platform: platform, Agents: c}

	record := func(name string) event.Step {
		t.Helper()
		process := &event.Process{Binary: "/bin/login", Arguments: "--user emp-1 --password=x"}
		step := event.Step{Namespace: "team-a", Agent: name, Kind: event.KindToolCall, Error: "no access for emp-1",
			Request: json.RawMessage(`{"password":"x","note":"emp-1 and cust-2"}`), Response: json.RawMessage(`{"ok":true}`), Process: process}
		if err := r.Record(ctx, []event.Step{step}); err != nil {
			t.Fatal(err)
		}
		if process.Arguments != "--user emp-1 --password=x" {
			t.Error("the process of the event was changed")
		}
		return next.steps[len(next.steps)-1]
	}
	check := func(what string, s event.Step, request, response, command, message string) {
		t.Helper()
		if string(s.Request) != request || string(s.Response) != response || s.Process.Arguments != command || s.Error != message {
			t.Errorf("%s: request %s, response %s, command %q, error %q", what, s.Request, s.Response, s.Process.Arguments, s.Error)
		}
	}
	const m = redact.Marker
	check("patterns of the agent", record("triage"),
		`{"note":"`+m+` and `+m+`","password":"`+m+`"}`, `{"ok":true}`, "--user "+m+" --password="+m, "no access for "+m)
	check("no patterns of the agent", record("plain"),
		`{"note":"emp-1 and `+m+`","password":"`+m+`"}`, `{"ok":true}`, "--user emp-1 --password="+m, "no access for emp-1")
	check("unknown agent", record("other"), "", "", m, m)

	// The patterns apply to the last steps of a deleted agent, and as soon as they change.
	agent.Spec.Observability.RedactPatterns = []string{"access"}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if got := record("triage"); got.Error != "no "+m+" for emp-1" {
		t.Errorf("after a change: error %q", got.Error)
	}
	if err := c.Delete(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if got := record("triage"); got.Error != "no "+m+" for emp-1" {
		t.Errorf("after the deletion: error %q", got.Error)
	}

	// Steps without content need no agent. Others are sent again if it cannot be read.
	unavailable = errors.New("the cache is not ready")
	if err := r.Record(ctx, []event.Step{{Namespace: "team-a", Agent: "plain", Kind: event.KindEgress}}); err != nil {
		t.Errorf("step without content: %v", err)
	}
	recorded := len(next.steps)
	if err := r.Record(ctx, []event.Step{{Namespace: "team-a", Agent: "plain", Error: "x"}}); !errors.Is(err, unavailable) || len(next.steps) != recorded {
		t.Errorf("unavailable agents: %v, %d recorded", err, len(next.steps)-recorded)
	}
}
