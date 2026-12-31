package cli

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/revision"
)

// serveRollout gives the agent triage four revisions with the images 1 to 4: 1 was
// superseded, 2 rejected, 3 is stable and 4 the candidate of the agent's spec.
func serveRollout(api *fakeAPI) {
	ago := func(d time.Duration) *metav1.Time { t := metav1.NewTime(time.Now().Add(-d)); return &t }
	agent := &kapv1alpha1.Agent{
		TypeMeta:   metav1.TypeMeta{Kind: "Agent", APIVersion: "kap.dev/v1alpha1"},
		ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", Generation: 7, ResourceVersion: "70"},
		Spec: kapv1alpha1.AgentSpec{
			Mode:     kapv1alpha1.AgentModeService,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "triage:4"}}}}},
			Tools:    []kapv1alpha1.ToolAccess{{Server: "tickets"}, {Server: "crm"}},
			Rollout:  &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}, {Weight: 50}}},
		},
		Status: kapv1alpha1.AgentStatus{
			StableRevision: "triage-3", CandidateRevision: "triage-4",
			Rollout: &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutProgressing, Revision: "triage-4", Step: 2, Weight: 50, StepStartedAt: ago(12 * time.Minute),
				Message: "gate errors: the candidate has 7 of 20 runs"},
			Conditions: []metav1.Condition{{Type: kapv1alpha1.ConditionRolledOut, Status: metav1.ConditionFalse, Reason: "Progressing", ObservedGeneration: 7}},
		},
	}
	api.agent, api.revisions = agent, nil
	for i, status := range []kapv1alpha1.AgentRevisionStatus{
		{Phase: kapv1alpha1.RevisionSuperseded, PromotedAt: ago(72 * time.Hour)},
		{Phase: kapv1alpha1.RevisionRejected, RejectedAt: ago(48 * time.Hour), Message: "gate errors failed"},
		{Phase: kapv1alpha1.RevisionStable, PromotedAt: ago(24 * time.Hour)},
		{Phase: kapv1alpha1.RevisionCandidate, Analysis: &kapv1alpha1.RevisionAnalysis{Step: 2, Runs: 7, StepRuns: 2, StableRuns: 90,
			Gates: []kapv1alpha1.GateStatus{{Name: "errors", Result: kapv1alpha1.GatePending, Value: "1.5", Message: "the candidate has 7 of 20 runs"}}}},
	} {
		n := string(rune('1' + i))
		rev := kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Name: "triage-" + n, Namespace: "team-a", CreationTimestamp: *ago(time.Hour)},
			Spec: revision.Snapshot(&agent.Spec), Status: status}
		rev.Spec.Agent, rev.Spec.Revision = "triage", int64(i+1)
		rev.Spec.Template.Spec.Containers[0].Image = "triage:" + n
		if i < 3 {
			rev.Spec.Tools = rev.Spec.Tools[:1]
		}
		api.revisions = append(api.revisions, rev)
	}
	other := kapv1alpha1.AgentRevision{ObjectMeta: metav1.ObjectMeta{Name: "billing-1", Namespace: "team-a"}, Spec: kapv1alpha1.AgentRevisionSpec{Agent: "billing", Revision: 1}}
	api.revisions = append(api.revisions, other)
}

func TestRolloutStatusAndHistory(t *testing.T) {
	api, kap := setup(t)
	serveRollout(api)
	code, out, errOut := kap("rollout", "status", "triage")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"Phase:       Progressing", "Stable:      triage-3", "Candidate:   triage-4", "2 of 2 at 50%, since 12m",
		"7 ended, 2 of them during step 2", "errors   Pending   1.5     -"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	code, out, _ = kap("rollout", "history", "triage")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 5 || !strings.HasPrefix(lines[1], "triage-4   Candidate") || !strings.Contains(lines[3], "gate errors failed") {
		t.Errorf("history:\n%s", out)
	}
	api.agent.Spec.Rollout = nil
	if code, _, errOut := kap("rollout", "status", "triage"); code != 1 || !strings.Contains(errOut, "has no revisions") {
		t.Errorf("agent without a rollout: exit %d: %s", code, errOut)
	}
}

func TestRolloutDecisions(t *testing.T) {
	api, kap := setup(t)
	last := func() string { return api.patches[len(api.patches)-1] }
	for _, tc := range []struct {
		name  string
		setup func()
		args  []string
		out   string
		patch string
		err   string
	}{
		{"promote", nil, []string{"promote", "triage"}, "revision triage-4 of agent team-a/triage promoted",
			`{"metadata":{"annotations":{"rollout.kap.dev/promote":"triage-4","rollout.kap.dev/reject":null}}}`, ""},
		{"reject", nil, []string{"reject", "triage"}, "revision triage-4 of agent team-a/triage rejected",
			`{"metadata":{"annotations":{"rollout.kap.dev/promote":null,"rollout.kap.dev/reject":"triage-4"}}}`, ""},
		{"retry a candidate", nil, []string{"retry", "triage"}, "", "", "revision triage-4 was not rejected"},
		{"retry", func() {
			api.agent.Status.CandidateRevision = ""
			api.revisions[3].Status.Phase = kapv1alpha1.RevisionRejected
		}, []string{"retry", "triage"}, "revision triage-4 of agent team-a/triage rolled out again", `{"metadata":{"annotations":{"rollout.kap.dev/retry":"triage-4"}}}`, ""},
		{"reject without a rollout", func() { api.agent.Status.CandidateRevision = "" }, []string{"reject", "triage"}, "", "", "no rollout in progress"},
		{"promote the stable revision", func() { api.agent.Status.StableRevision = "triage-4" }, []string{"promote", "triage"}, "", "", "already the stable one"},
		{"unobserved change", func() { api.agent.Generation++ }, []string{"promote", "triage"}, "", "", "has not observed the latest change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveRollout(api)
			if tc.setup != nil {
				tc.setup()
			}
			code, out, errOut := kap(append([]string{"rollout"}, tc.args...)...)
			if tc.err != "" {
				if code != 1 || !strings.Contains(errOut, tc.err) {
					t.Errorf("exit %d: %s", code, errOut)
				}
				return
			}
			if code != 0 || strings.TrimSpace(out) != tc.out || last() != "application/merge-patch+json "+tc.patch {
				t.Errorf("exit %d, %q, %s\npatch = %s", code, out, errOut, last())
			}
		})
	}
}

func TestRolloutUndo(t *testing.T) {
	api, kap := setup(t)
	for _, tc := range []struct {
		name  string
		setup func()
		args  []string
		out   string
		image string
		err   string
	}{
		{"during a rollout", nil, nil, "returned to revision triage-3", "triage:3", ""},
		{"after a rollout", func() {
			api.agent.Status.StableRevision, api.agent.Status.CandidateRevision = "triage-4", ""
			api.revisions[2].Status.Phase, api.revisions[3].Status.Phase = kapv1alpha1.RevisionSuperseded, kapv1alpha1.RevisionStable
		}, nil, "returned to revision triage-3", "triage:3", ""},
		{"of an unobserved change", func() { api.agent.Generation++ }, nil, "returned to revision triage-3", "triage:3", ""},
		{"to a revision", nil, []string{"--to", "triage-1"}, "returned to revision triage-1", "triage:1", ""},
		{"to a rejected revision", nil, []string{"--to", "triage-2"}, "was rejected before", "triage:2", ""},
		{"to the current revision", nil, []string{"--to", "triage-4"}, "", "", "already has the settings"},
		{"to a revision of another agent", nil, []string{"--to", "billing-1"}, "", "", "has no revision billing-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveRollout(api)
			if tc.setup != nil {
				tc.setup()
			}
			code, out, errOut := kap(append([]string{"rollout", "undo", "triage"}, tc.args...)...)
			if tc.err != "" {
				if code != 1 || !strings.Contains(errOut, tc.err) {
					t.Errorf("exit %d: %s", code, errOut)
				}
				return
			}
			patch := api.patches[len(api.patches)-1]
			if code != 0 || !strings.Contains(out, tc.out) || !strings.Contains(patch, `"image":"`+tc.image+`"`) ||
				!strings.Contains(patch, `"tools":[{"server":"tickets"}]`) || !strings.Contains(patch, `"resourceVersion":"70"`) {
				t.Errorf("exit %d, %q, %s\npatch = %s", code, out, errOut, patch)
			}
		})
	}
}

func TestRolloutWait(t *testing.T) {
	old := rolloutPollInterval
	rolloutPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { rolloutPollInterval = old })
	api, kap := setup(t)
	serveRollout(api)
	if code, out, errOut := kap("rollout", "status", "triage", "--wait", "--timeout", "100ms"); code != 1 || !strings.Contains(errOut, "did not end within 100ms") ||
		strings.Count(out, "step 2 of 2 at 50%: gate errors: the candidate has 7 of 20 runs") != 1 {
		t.Errorf("exit %d: %s%s", code, out, errOut)
	}
	api.changeAgent(func(a *kapv1alpha1.Agent) {
		a.Status.CandidateRevision = ""
		a.Status.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutRejected, Revision: "triage-4", Message: "gate errors failed"}
	})
	if code, out, _ := kap("rollout", "status", "triage", "--wait"); code != 1 || !strings.Contains(out, "Rejected:   triage-4") {
		t.Errorf("rejected: exit %d: %s", code, out)
	}
	api.changeAgent(func(a *kapv1alpha1.Agent) {
		a.Status.StableRevision, a.Status.CandidateRevision = "triage-4", ""
		a.Status.Rollout = &kapv1alpha1.RolloutStatus{Phase: kapv1alpha1.RolloutComplete, Revision: "triage-4"}
	})
	if code, out, _ := kap("rollout", "status", "triage", "--wait"); code != 0 || !strings.Contains(out, "Complete") {
		t.Errorf("complete: exit %d: %s", code, out)
	}
	// A status of an earlier generation does not end the wait.
	api.changeAgent(func(a *kapv1alpha1.Agent) { a.Generation++ })
	if code, _, _ := kap("rollout", "status", "triage", "--wait", "--timeout", "50ms"); code != 1 {
		t.Error("the wait ended before the controller observed the agent")
	}
}
