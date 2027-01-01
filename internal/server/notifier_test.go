package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/dataplane/config"
)

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestNotifier(t *testing.T) {
	var n Notifier
	a, stopA := n.Watch(agentTopic("team-a", "triage"), namespaceTopic("team-a"))
	b, stopB := n.Watch(agentTopic("team-a", "billing"), namespaceTopic("team-a"))
	c, stopC := n.Watch(agentTopic("team-b", "triage"))
	n.Notify(agentTopic("team-a", "triage"), agentTopic("team-c", "triage"))
	if !closed(a) || closed(b) || closed(c) {
		t.Error("a change of an agent did not notify exactly its own request")
	}
	n.Notify(namespaceTopic("team-a"))
	if !closed(b) || closed(c) {
		t.Error("a change in a namespace did not notify exactly the requests of its agents")
	}
	n.NotifyAll()
	if !closed(c) {
		t.Error("not all requests were notified")
	}
	d, stopD := n.Watch(agentTopic("team-a", "triage"))
	for _, stop := range []func(){stopA, stopB, stopC, stopD, stopD} {
		stop()
	}
	n.NotifyAll()
	if closed(d) || len(n.waiting) != 0 {
		t.Errorf("a request that no longer waits was notified, or remains: %v", n.waiting)
	}
}

// notifierObjects are two agents of different namespaces, of which one calls the
// other on behalf of its users.
func notifierObjects() []client.Object {
	meta := func(ns, name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(ns + "/" + name), Generation: 1}
	}
	pod := meta("team-a", "caller-0")
	pod.Labels = map[string]string{kapv1alpha1.LabelAgent: "caller"}
	oidc := kapv1alpha1.IdentityProviderSpec{Issuer: "https://login.example.com"}
	return []client.Object{
		&corev1.Pod{ObjectMeta: pod, Spec: corev1.PodSpec{ServiceAccountName: "kap-agent-caller"}},
		&kapv1alpha1.Agent{ObjectMeta: meta("team-a", "caller"), Spec: kapv1alpha1.AgentSpec{
			Models: []kapv1alpha1.ModelAccess{{Provider: "models"}},
			Tools:  []kapv1alpha1.ToolAccess{{Server: "tools"}},
			Agents: []kapv1alpha1.AgentAccess{{Namespace: "team-b", Agent: "callee"}},
		}},
		&kapv1alpha1.Agent{ObjectMeta: meta("team-b", "callee"), Spec: kapv1alpha1.AgentSpec{
			A2A:   &kapv1alpha1.A2ASpec{URL: "http://callee.team-b", Callers: []kapv1alpha1.A2ACaller{{Namespace: "team-a"}}},
			Users: &kapv1alpha1.UsersSpec{IdentityProvider: "login", Audiences: []string{"callee"}},
		}},
		&kapv1alpha1.Agent{ObjectMeta: meta("team-a", "other")},
		&kapv1alpha1.AgentPolicy{ObjectMeta: meta("team-a", "policy")},
		&kapv1alpha1.AgentPolicy{ObjectMeta: meta("team-b", "policy")},
		&kapv1alpha1.AgentBudget{ObjectMeta: meta("team-a", "budget")},
		&kapv1alpha1.ModelProvider{ObjectMeta: meta("team-a", "models")},
		&kapv1alpha1.ToolServer{ObjectMeta: meta("team-a", "tools")},
		&kapv1alpha1.IdentityProvider{ObjectMeta: meta("team-b", "login"), Spec: oidc},
	}
}

type countingBuilder struct {
	Builder
	builds atomic.Int64
}

func (b *countingBuilder) Build(ctx context.Context, namespace, agent, revision string) (*config.Bundle, error) {
	b.builds.Add(1)
	return b.Builder.Build(ctx, namespace, agent, revision)
}

// TestConfigHandlerEvaluatesRelevantChanges applies changes the way an informer
// reports them. A sidecar must receive all that change its configuration, and the
// server should not evaluate its request for others.
func TestConfigHandlerEvaluatesRelevantChanges(t *testing.T) {
	updated := func(change func(client.Object)) func(client.Object) client.Object {
		return func(o client.Object) client.Object {
			o = o.DeepCopyObject().(client.Object)
			change(o)
			return o
		}
	}
	spec := func(change func(client.Object)) func(client.Object) client.Object {
		return updated(func(o client.Object) { change(o); o.SetGeneration(o.GetGeneration() + 1) })
	}
	deleted := func(client.Object) client.Object { return nil }
	tests := []struct {
		name    string
		object  client.Object
		change  func(client.Object) client.Object
		changes bool
	}{
		{"spec of the agent", &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "caller"}},
			spec(func(o client.Object) { o.(*kapv1alpha1.Agent).Spec.Tools = nil }), true},
		{"labels of the agent", &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "caller"}},
			updated(func(o client.Object) { o.SetLabels(map[string]string{"tier": "prod"}) }), true},
		{"stopped run", &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "caller"}},
			updated(func(o client.Object) {
				o.SetAnnotations(map[string]string{kapv1alpha1.AnnotationStopRunPrefix + "run-1": ""})
			}), true},
		{"status of the agent", &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "caller"}},
			updated(func(o client.Object) { o.(*kapv1alpha1.Agent).Status.ObservedGeneration = 7 }), false},
		{"other agent", &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "other"}},
			spec(func(o client.Object) { o.(*kapv1alpha1.Agent).Spec.Owner = "someone" }), false},
		{"policy", &kapv1alpha1.AgentPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "policy"}},
			spec(func(o client.Object) { o.(*kapv1alpha1.AgentPolicy).Spec.Mode = kapv1alpha1.PolicyModeDryRun }), true},
		{"deleted policy", &kapv1alpha1.AgentPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "policy"}}, deleted, true},
		{"policy of another namespace", &kapv1alpha1.AgentPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "policy"}}, deleted, false},
		{"spec of a budget", &kapv1alpha1.AgentBudget{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "budget"}},
			spec(func(o client.Object) {
				o.(*kapv1alpha1.AgentBudget).Spec.OnExhausted = kapv1alpha1.ExhaustionActionAlert
			}), true},
		{"usage of a budget", &kapv1alpha1.AgentBudget{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "budget"}},
			updated(func(o client.Object) { o.(*kapv1alpha1.AgentBudget).Status.Usage.Tokens = 100 }), false},
		{"provider", &kapv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "models"}},
			spec(func(o client.Object) { o.(*kapv1alpha1.ModelProvider).Spec.BaseURL = "https://new.example.com" }), true},
		{"tool server", &kapv1alpha1.ToolServer{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "tools"}}, deleted, true},
		{"called agent", &kapv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "callee"}},
			spec(func(o client.Object) { o.(*kapv1alpha1.Agent).Spec.A2A.URL = "http://new.team-b" }), true},
		{"identity provider of the called agent", &kapv1alpha1.IdentityProvider{ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "login"}},
			spec(func(o client.Object) { o.(*kapv1alpha1.IdentityProvider).Spec.Issuer = "https://new.example.com" }), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(notifierObjects()...).Build()
			b := &countingBuilder{Builder: &BundleBuilder{Reader: c, Secrets: c}}
			h := &ConfigHandler{
				Auth:    staticAuth{"agent": {Namespace: "team-a", ServiceAccount: "kap-agent-caller", PodName: "caller-0", PodUID: "team-a/caller-0"}},
				Builder: b, Notifier: &Notifier{}, Pods: &PodVerifier{Reader: c}, MaxWait: 5 * time.Second,
			}
			features := "&features=approvals,a2a,users"
			var before config.Bundle
			if w := get(h, "agent", "?"+features); json.Unmarshal(w.Body.Bytes(), &before) != nil || len(before.Peers) != 1 || before.Peers[0].Users == nil {
				t.Fatalf("bundle = %d %s", w.Code, w.Body)
			}
			wait := "1m"
			if !tt.changes {
				wait = "300ms"
			}
			result := make(chan *httptest.ResponseRecorder)
			go func() { result <- get(h, "agent", "?version="+before.Version+"&wait="+wait+features) }()
			time.Sleep(50 * time.Millisecond)
			builds := b.builds.Load()

			if err := c.Get(ctx, client.ObjectKeyFromObject(tt.object), tt.object); err != nil {
				t.Fatal(err)
			}
			if after := tt.change(tt.object); after == nil {
				if err := c.Delete(ctx, tt.object); err != nil {
					t.Fatal(err)
				}
				h.Notifier.handler().OnDelete(tt.object)
			} else {
				old := tt.object.DeepCopyObject()
				if err := c.Update(ctx, after); err != nil {
					t.Fatal(err)
				}
				h.Notifier.handler().OnUpdate(old, after)
			}
			w := <-result
			if changed := w.Code == http.StatusOK; changed != tt.changes {
				t.Errorf("status = %d, want the change to be delivered: %v", w.Code, tt.changes)
			}
			if !tt.changes && b.builds.Load() != builds {
				t.Errorf("the configuration was built %d times for an irrelevant change", b.builds.Load()-builds)
			}
		})
	}
}

func TestAffectsSidecars(t *testing.T) {
	agent := func(change func(*kapv1alpha1.Agent)) *kapv1alpha1.Agent {
		a := &kapv1alpha1.Agent{Status: kapv1alpha1.AgentStatus{StableRevision: "r1", CandidateRevision: "r2",
			Rollout: &kapv1alpha1.RolloutStatus{Step: 1}}}
		change(a)
		return a
	}
	for name, tt := range map[string]struct {
		change func(*kapv1alpha1.Agent)
		want   bool
	}{
		"stable revision":    {func(a *kapv1alpha1.Agent) { a.Status.StableRevision = "r2" }, true},
		"candidate revision": {func(a *kapv1alpha1.Agent) { a.Status.CandidateRevision = "" }, true},
		"replaced revision":  {func(a *kapv1alpha1.Agent) { a.Status.Rollout.ReplacedRevision = "r0" }, true},
		"step of a rollout":  {func(a *kapv1alpha1.Agent) { a.Status.Rollout.Step = 2 }, false},
		"replaced agent":     {func(a *kapv1alpha1.Agent) { a.UID = "other" }, true},
		"nothing":            {func(*kapv1alpha1.Agent) {}, false},
	} {
		if got := affectsSidecars(agent(func(*kapv1alpha1.Agent) {}), agent(tt.change)); got != tt.want {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
	pending, assigned := &kapv1alpha1.AgentTask{}, &kapv1alpha1.AgentTask{Status: kapv1alpha1.AgentTaskStatus{RunID: "uid"}}
	if !affectsSidecars(pending, assigned) || affectsSidecars(assigned, assigned) {
		t.Error("only the assignment of a task to a pod must be reported")
	}
	if got := objectTopics(&kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage-1"},
		Spec: kapv1alpha1.AgentRevisionSpec{Agent: "triage"}}); !slices.Equal(got, []topic{agentTopic("team-a", "triage")}) {
		t.Errorf("topics of a revision = %v", got)
	}
}
