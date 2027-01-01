package revision

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func testAgent() *kapv1alpha1.Agent {
	return &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "triage"},
		Spec: kapv1alpha1.AgentSpec{
			Owner: "payments",
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "triage:1"}}},
			}},
			Models:  []kapv1alpha1.ModelAccess{{Provider: "openai", Allow: []string{"gpt-*"}}},
			Tools:   []kapv1alpha1.ToolAccess{{Server: "github"}, {Server: "jira", Allow: []string{"get_issue", "add_comment"}}},
			Agents:  []kapv1alpha1.AgentAccess{{Agent: "research"}},
			Egress:  &kapv1alpha1.EgressSpec{AllowedHosts: []string{"example.com", "example.org"}},
			Limits:  &kapv1alpha1.RunLimits{MaxSteps: ptr.To[int32](10)},
			Rollout: &kapv1alpha1.RolloutSpec{},
		},
	}
}

func revisionOf(agent *kapv1alpha1.Agent, name string, mutate func(*kapv1alpha1.AgentRevisionSpec)) *kapv1alpha1.AgentRevision {
	rev := &kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Namespace: agent.Namespace, Name: name}, Spec: Snapshot(&agent.Spec)}
	rev.Spec.Agent = agent.Name
	if mutate != nil {
		mutate(&rev.Spec)
	}
	return rev
}

func TestHash(t *testing.T) {
	hash := func(a *kapv1alpha1.Agent) string {
		t.Helper()
		s := Snapshot(&a.Spec)
		h, err := Hash(&s)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash(testAgent())

	same := map[string]func(*kapv1alpha1.Agent){
		"owner":    func(a *kapv1alpha1.Agent) { a.Spec.Owner = "platform" },
		"replicas": func(a *kapv1alpha1.Agent) { a.Spec.Replicas = ptr.To[int32](5) },
		"suspend":  func(a *kapv1alpha1.Agent) { a.Spec.Suspend = true },
		"rollout":  func(a *kapv1alpha1.Agent) { a.Spec.Rollout.Steps = []kapv1alpha1.RolloutStep{{Weight: 10}} },
		"warm pool": func(a *kapv1alpha1.Agent) {
			a.Spec.Runtime = &kapv1alpha1.RuntimeSpec{WarmPool: &kapv1alpha1.WarmPoolSpec{Size: 3}}
		},
	}
	for name, mutate := range same {
		a := testAgent()
		mutate(a)
		if hash(a) != base {
			t.Errorf("%s changes the revision", name)
		}
	}
	different := map[string]func(*kapv1alpha1.Agent){
		"image":  func(a *kapv1alpha1.Agent) { a.Spec.Workload.Template.Spec.Containers[0].Image = "triage:2" },
		"model":  func(a *kapv1alpha1.Agent) { a.Spec.Models[0].Allow = []string{"o4"} },
		"tool":   func(a *kapv1alpha1.Agent) { a.Spec.Tools = a.Spec.Tools[:1] },
		"agent":  func(a *kapv1alpha1.Agent) { a.Spec.Agents = nil },
		"egress": func(a *kapv1alpha1.Agent) { a.Spec.Egress.AllowedHosts = nil },
		"limits": func(a *kapv1alpha1.Agent) { a.Spec.Limits.MaxSteps = ptr.To[int32](11) },
		"concurrency": func(a *kapv1alpha1.Agent) {
			a.Spec.Concurrency = &kapv1alpha1.ConcurrencySpec{MaxRunsPerPod: 1}
		},
		"runtime": func(a *kapv1alpha1.Agent) {
			a.Spec.Runtime = &kapv1alpha1.RuntimeSpec{RuntimeClassName: ptr.To("gvisor"), WarmPool: &kapv1alpha1.WarmPoolSpec{Size: 3}}
		},
	}
	for name, mutate := range different {
		a := testAgent()
		mutate(a)
		if hash(a) == base {
			t.Errorf("%s does not change the revision", name)
		}
	}

	numbered := Snapshot(&testAgent().Spec)
	numbered.Agent, numbered.Revision = "triage", 7
	if h, _ := Hash(&numbered); h != base {
		t.Error("the hash depends on the number of the revision")
	}
}

func TestApplyRestoresTheSnapshot(t *testing.T) {
	agent := testAgent()
	rev := revisionOf(agent, "triage-1", nil)
	changed := agent.DeepCopy()
	changed.Spec.Workload.Template.Spec.Containers[0].Image = "triage:2"
	changed.Spec.Tools, changed.Spec.Limits, changed.Spec.Egress = nil, nil, nil
	changed.Spec.Concurrency = &kapv1alpha1.ConcurrencySpec{MaxRunsPerPod: 1}
	changed.Spec.Suspend = true
	changed.Spec.Runtime = &kapv1alpha1.RuntimeSpec{RuntimeClassName: ptr.To("gvisor"), WarmPool: &kapv1alpha1.WarmPoolSpec{Size: 3}}

	got := Apply(changed, rev)
	if rt := got.Spec.Runtime; rt == nil || rt.RuntimeClassName != nil || rt.WarmPool == nil || rt.WarmPool.Size != 3 {
		t.Errorf("runtime = %+v, want that of the revision with the agent's warm pool", got.Spec.Runtime)
	}
	if got.Spec.Workload.Template.Spec.Containers[0].Image != "triage:1" || len(got.Spec.Tools) != 2 || got.Spec.Limits == nil || got.Spec.Egress == nil || got.Spec.Concurrency != nil {
		t.Errorf("spec = %+v, want the settings of the revision", got.Spec)
	}
	if !got.Spec.Suspend {
		t.Error("a revision undoes the suspension of the agent")
	}
	if changed.Spec.Workload.Template.Spec.Containers[0].Image != "triage:2" {
		t.Error("the agent was altered")
	}
}

func TestGoverning(t *testing.T) {
	agent := testAgent()
	if got := Governing(agent, "triage-9"); got != "" {
		t.Errorf("without a stable revision = %q, want the spec", got)
	}
	agent.Status = kapv1alpha1.AgentStatus{
		StableRevision: "triage-2", CandidateRevision: "triage-3",
		Rollout: &kapv1alpha1.RolloutStatus{ReplacedRevision: "triage-1"},
	}
	for pod, want := range map[string]string{
		"":         "triage-2",
		"triage-1": "triage-1",
		"triage-2": "triage-2",
		"triage-3": "triage-3",
		// Naming an earlier revision does not restore its grants.
		"triage-0": "triage-2",
	} {
		if got := Governing(agent, pod); got != want {
			t.Errorf("Governing(%q) = %q, want %q", pod, got, want)
		}
	}
	agent.Spec.Rollout = nil
	if got := Governing(agent, "triage-3"); got != "" {
		t.Errorf("without a rollout = %q, want the spec", got)
	}
}

func TestEffectiveAndUnion(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := kapv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := testAgent()
	stable := revisionOf(agent, "triage-1", func(s *kapv1alpha1.AgentRevisionSpec) {
		s.Tools = []kapv1alpha1.ToolAccess{{Server: "jira", Allow: []string{"get_issue"}}}
		s.Egress = nil
	})
	candidate := revisionOf(agent, "triage-2", nil)
	foreign := revisionOf(agent, "triage-3", func(s *kapv1alpha1.AgentRevisionSpec) { s.Agent = "other" })
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stable, candidate, foreign).Build()
	ctx := context.Background()
	agent.Status = kapv1alpha1.AgentStatus{StableRevision: "triage-1", CandidateRevision: "triage-2"}

	got, err := Effective(ctx, c, agent, "")
	if err != nil || len(got.Spec.Tools) != 1 || got.Spec.Egress != nil {
		t.Errorf("stable pods are governed by %+v, %v", got.Spec, err)
	}
	if got, err = Effective(ctx, c, agent, "triage-2"); err != nil || len(got.Spec.Tools) != 2 {
		t.Errorf("candidate pods are governed by %+v, %v", got.Spec, err)
	}

	union, err := Union(ctx, c, agent)
	if err != nil {
		t.Fatal(err)
	}
	if len(union.Spec.Tools) != 2 || !slices.Equal(union.Spec.Tools[0].Allow, []string{"get_issue", "add_comment"}) {
		t.Errorf("tools = %+v", union.Spec.Tools)
	}
	if union.Spec.Egress == nil || len(union.Spec.Egress.AllowedHosts) != 2 || len(union.Spec.Agents) != 1 || len(union.Spec.Models) != 1 {
		t.Errorf("union = %+v", union.Spec)
	}

	agent.Status.StableRevision = "triage-3"
	if _, err := Effective(ctx, c, agent, ""); err == nil || !strings.Contains(err.Error(), "belongs to agent other") {
		t.Errorf("revision of another agent = %v", err)
	}
	agent.Status.StableRevision = "triage-8"
	if _, err := Effective(ctx, c, agent, ""); err == nil {
		t.Error("a missing revision does not fail")
	}
}

func TestUnionOfUnrestrictedGrant(t *testing.T) {
	if got := unionPatterns(nil, []string{"get_issue"}); got != nil {
		t.Errorf("union with all = %v, want all", got)
	}
	if got := unionPatterns([]string{"a", "b"}, []string{"b", "c"}); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("union = %v", got)
	}
}

func TestOnlyRevokes(t *testing.T) {
	tests := map[string]struct {
		mutate func(*kapv1alpha1.AgentSpec)
		want   bool
	}{
		"no change":           {func(*kapv1alpha1.AgentSpec) {}, true},
		"tool server removed": {func(s *kapv1alpha1.AgentSpec) { s.Tools = s.Tools[1:] }, true},
		"tool removed":        {func(s *kapv1alpha1.AgentSpec) { s.Tools[1].Allow = []string{"get_issue"} }, true},
		"all tools narrowed":  {func(s *kapv1alpha1.AgentSpec) { s.Tools[0].Allow = []string{"get_repo"} }, true},
		"list to all tools":   {func(s *kapv1alpha1.AgentSpec) { s.Tools[1].Allow = nil }, false},
		"tool added":          {func(s *kapv1alpha1.AgentSpec) { s.Tools[1].Allow = append(s.Tools[1].Allow, "delete_issue") }, false},
		"provider added": {func(s *kapv1alpha1.AgentSpec) {
			s.Models = append(s.Models, kapv1alpha1.ModelAccess{Provider: "anthropic"})
		}, false},
		"host removed":   {func(s *kapv1alpha1.AgentSpec) { s.Egress.AllowedHosts = s.Egress.AllowedHosts[:1] }, true},
		"egress removed": {func(s *kapv1alpha1.AgentSpec) { s.Egress = nil }, true},
		"host replaced":  {func(s *kapv1alpha1.AgentSpec) { s.Egress.AllowedHosts[0] = "example.net" }, false},
		"agent removed":  {func(s *kapv1alpha1.AgentSpec) { s.Agents = nil }, true},
		"same agent with its namespace": {func(s *kapv1alpha1.AgentSpec) {
			s.Agents = []kapv1alpha1.AgentAccess{{Agent: "research", Namespace: "team-a"}}
		}, true},
		"agent of another namespace": {func(s *kapv1alpha1.AgentSpec) {
			s.Agents = []kapv1alpha1.AgentAccess{{Agent: "research", Namespace: "team-b"}}
		}, false},
		"image with a removed tool": {func(s *kapv1alpha1.AgentSpec) {
			s.Tools = nil
			s.Workload.Template.Spec.Containers[0].Image = "triage:2"
		}, false},
		"higher limit": {func(s *kapv1alpha1.AgentSpec) { s.Limits.MaxSteps = ptr.To[int32](100) }, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			from, to := testAgent(), testAgent()
			tt.mutate(&to.Spec)
			f, n := Snapshot(&from.Spec), Snapshot(&to.Spec)
			got, err := OnlyRevokes(&f, &n, "team-a")
			if err != nil || got != tt.want {
				t.Errorf("OnlyRevokes = %v, %v, want %v", got, err, tt.want)
			}
		})
	}
}
