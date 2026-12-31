package server

import (
	"context"
	"net/http"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// startRollout makes the agent triage run two revisions: the stable triage-1 may
// use the tool server tickets, the candidate triage-2 crm as well.
func startRollout(t *testing.T, c client.Client) {
	t.Helper()
	ctx := context.Background()
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "triage"}, agent); err != nil {
		t.Fatal(err)
	}
	agent.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}}}
	stable := &kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage-1"}, Spec: revision.Snapshot(&agent.Spec)}
	stable.Spec.Agent = "triage"
	stable.Spec.Tools = []kapv1alpha1.ToolAccess{{Server: "tickets"}}
	stable.Spec.Limits = &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](5)}
	candidate := stable.DeepCopy()
	candidate.Name = "triage-2"
	candidate.Spec.Tools = []kapv1alpha1.ToolAccess{{Server: "tickets"}, {Server: "crm"}}
	candidate.Spec.Limits = &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](50)}
	agent.Spec.Tools, agent.Spec.Limits = candidate.Spec.Tools, candidate.Spec.Limits
	agent.Status.StableRevision, agent.Status.CandidateRevision = "triage-1", "triage-2"
	crm := &kapv1alpha1.ToolServer{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "crm"}, Spec: kapv1alpha1.ToolServerSpec{
		URL: "http://crm:8080/mcp", IdentityToken: &kapv1alpha1.IdentityTokenSpec{}}}
	for _, obj := range []client.Object{stable, candidate, crm} {
		if err := client.IgnoreAlreadyExists(c.Create(ctx, obj)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
}

// labelPod sets the revision of a pod.
func labelPod(t *testing.T, c client.Client, name, rev string) {
	t.Helper()
	ctx := context.Background()
	pod := &metav1.PartialObjectMetadata{}
	pod.SetGroupVersionKind(metav1.SchemeGroupVersion.WithKind("Pod"))
	pod.APIVersion = "v1"
	pod.Namespace, pod.Name = "team-a", name
	patch := client.RawPatch("application/merge-patch+json", []byte(`{"metadata":{"labels":{"`+kapv1alpha1.LabelRevision+`":"`+rev+`"}}}`))
	if err := c.Patch(ctx, pod, patch); err != nil {
		t.Fatal(err)
	}
}

func TestBundleOfRevision(t *testing.T) {
	ctx := context.Background()
	h, c := newHandler(t)
	startRollout(t, c)
	for rev, want := range map[string]struct {
		servers []string
		steps   int32
	}{
		"triage-1": {[]string{"tickets"}, 5},
		"triage-2": {[]string{"tickets", "crm"}, 50},
		"":         {[]string{"tickets"}, 5},
		"triage-7": {[]string{"tickets"}, 5},
	} {
		bundle, err := h.Builder.Build(ctx, "team-a", "triage", rev)
		if err != nil {
			t.Fatal(err)
		}
		var servers []string
		for i := range bundle.ToolServers {
			servers = append(servers, bundle.ToolServers[i].Name)
		}
		if !slices.Equal(servers, want.servers) || len(bundle.Agent.Spec.Tools) != len(want.servers) || *bundle.Agent.Spec.Limits.MaxSteps != want.steps {
			t.Errorf("bundle of %q: tool servers %v, limits %+v", rev, servers, bundle.Agent.Spec.Limits)
		}
	}

	// A missing revision must not widen or drop the configuration.
	if err := c.Delete(ctx, &kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage-1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Builder.Build(ctx, "team-a", "triage", ""); err == nil {
		t.Error("a bundle was built without the stable revision")
	}
}

func TestTokensOfRevision(t *testing.T) {
	h, c := newTokensHandler(t)
	startRollout(t, c)
	labelPod(t, c, "triage-abc", "triage-1")
	if rec, _ := postToken(h, "agent", TokenRequestBody{ToolServer: "crm"}); rec.Code != http.StatusForbidden {
		t.Errorf("token of a stable pod for a tool server of the candidate = %d %s", rec.Code, rec.Body)
	}
	labelPod(t, c, "triage-abc", "triage-2")
	if rec, _ := postToken(h, "agent", TokenRequestBody{ToolServer: "crm"}); rec.Code != http.StatusOK {
		t.Errorf("token of a candidate pod = %d %s", rec.Code, rec.Body)
	}
}

func TestAccessOfRevisions(t *testing.T) {
	_, c := newHandler(t)
	startRollout(t, c)
	ctx := context.Background()
	agent := &kapv1alpha1.Agent{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "triage"}, agent); err != nil {
		t.Fatal(err)
	}
	// The spec drops a grant that the running revisions still have.
	agent.Spec.Tools = nil
	api := &RecordsAPI{Agents: c}
	if got := toSummary(api.withRevisions(ctx, agent), nil).Tools; !slices.Equal(got, []string{"tickets/*", "crm/*"}) {
		t.Errorf("tools = %v, want those of both revisions", got)
	}
	src, err := api.accessSources(ctx, "team-a", "triage")
	if err != nil {
		t.Fatal(err)
	}
	if graph := src.compute(api.withRevisions(ctx, agent)); len(graph.Tools) != 2 {
		t.Errorf("tools of the access graph = %+v", graph.Tools)
	}
}
