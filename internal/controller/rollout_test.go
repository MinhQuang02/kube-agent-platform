package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

// serve plays the Deployment controller: it makes all pods of the Deployment's
// current template available.
func serve(t *testing.T, ns, name string) {
	t.Helper()
	setDeploymentStatus(t, ns, name, func(d *appsv1.Deployment) {
		n := ptr.Deref(d.Spec.Replicas, 1)
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n}
	})
}

func setDeploymentStatus(t *testing.T, ns, name string, mutate func(*appsv1.Deployment)) {
	t.Helper()
	eventually(t, "status of deployment "+name, func() error {
		d := &appsv1.Deployment{}
		if err := get(t, ns, name, d); err != nil {
			return err
		}
		mutate(d)
		return k8sClient.Status().Update(context.Background(), d)
	})
}

func waitForReplicas(t *testing.T, ns, name, rev string, replicas int32) *appsv1.Deployment {
	t.Helper()
	d := &appsv1.Deployment{}
	eventually(t, fmt.Sprintf("%d pods of %s in deployment %s", replicas, rev, name), func() error {
		if err := get(t, ns, name, d); err != nil {
			return err
		}
		if got := d.Spec.Template.Labels[kapv1alpha1.LabelRevision]; got != rev || ptr.Deref(d.Spec.Replicas, 1) != replicas {
			return fmt.Errorf("%d pods of %s", ptr.Deref(d.Spec.Replicas, 1), got)
		}
		return nil
	})
	return d
}

func waitForRollout(t *testing.T, agent *kapv1alpha1.Agent, phase kapv1alpha1.RolloutPhase, stable, candidate string, step int32) *kapv1alpha1.Agent {
	t.Helper()
	current := &kapv1alpha1.Agent{}
	eventually(t, fmt.Sprintf("rollout %s of %s", phase, stable), func() error {
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		st := &current.Status
		if st.Rollout == nil || st.Rollout.Phase != phase || st.StableRevision != stable || st.CandidateRevision != candidate || st.Rollout.Step != step {
			return fmt.Errorf("stable %q, candidate %q, rollout %+v", st.StableRevision, st.CandidateRevision, st.Rollout)
		}
		return nil
	})
	return current
}

func waitForRevision(t *testing.T, ns, name string, phase kapv1alpha1.RevisionPhase) *kapv1alpha1.AgentRevision {
	t.Helper()
	rev := &kapv1alpha1.AgentRevision{}
	eventually(t, fmt.Sprintf("revision %s is %s", name, phase), func() error {
		if err := get(t, ns, name, rev); err != nil {
			return err
		}
		if rev.Status.Phase != phase {
			return fmt.Errorf("phase %q", rev.Status.Phase)
		}
		return nil
	})
	return rev
}

func setImage(image string) func(*kapv1alpha1.Agent) {
	return func(a *kapv1alpha1.Agent) { a.Spec.Workload.Template.Spec.Containers[0].Image = image }
}

func annotate(key, value string) func(*kapv1alpha1.Agent) {
	return func(a *kapv1alpha1.Agent) {
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[key] = value
	}
}

func createRevisionPod(t *testing.T, ns, name, rev string) {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{kapv1alpha1.LabelAgent: "triage", kapv1alpha1.LabelRevision: rev}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "example.com/triage:1.0"}}},
	}
	if err := k8sClient.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
}

const candidateName = "kap-candidate-triage"

func TestRolloutInSteps(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Replicas = ptr.To[int32](4)
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 25}, {Weight: 50}}}
	})

	// The first revision is stable at once.
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)
	d := waitForReplicas(t, ns, "triage", "triage-1", 4)
	if d.Spec.Template.Labels[kapv1alpha1.LabelTrack] != kapv1alpha1.TrackStable || d.Spec.Template.Labels["app"] != "triage" {
		t.Errorf("labels = %v", d.Spec.Template.Labels)
	}
	first := waitForRevision(t, ns, "triage-1", kapv1alpha1.RevisionStable)
	if first.Spec.Revision != 1 || first.Spec.Agent != "triage" || first.Status.PromotedAt == nil || !metav1.IsControlledBy(first, agent) {
		t.Errorf("first revision = %+v", first)
	}
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionRolledOut, metav1.ConditionTrue, "Complete")
	serve(t, ns, "triage")
	createRevisionPod(t, ns, "old", "triage-1")

	// Settings outside of revisions do not start a rollout.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Owner = "payments" })
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)

	// The stable revision keeps all pods until the candidate has some.
	updateAgent(t, agent, setImage("example.com/triage:2.0"))
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "triage-1", "triage-2", 1)
	d = waitForReplicas(t, ns, candidateName, "triage-2", 1)
	if d.Spec.Template.Labels[kapv1alpha1.LabelTrack] != kapv1alpha1.TrackCandidate || d.Spec.Selector.MatchLabels[kapv1alpha1.LabelTrack] != kapv1alpha1.TrackCandidate {
		t.Errorf("candidate = %v, selector %v", d.Spec.Template.Labels, d.Spec.Selector.MatchLabels)
	}
	if got := d.Spec.Template.Spec.Containers[0].Image; got != "example.com/triage:2.0" {
		t.Errorf("candidate image = %s", got)
	}
	if got := waitForReplicas(t, ns, "triage", "triage-1", 4).Spec.Template.Spec.Containers[0].Image; got != "example.com/triage:1.0" {
		t.Errorf("stable image = %s", got)
	}
	waitForRevision(t, ns, "triage-2", kapv1alpha1.RevisionCandidate)
	current := waitForAgentCondition(t, agent, kapv1alpha1.ConditionRolledOut, metav1.ConditionFalse, "Progressing")
	if c := meta.FindStatusCondition(current.Status.Conditions, kapv1alpha1.ConditionRolledOut); c.Message != "the agent runs revision triage-1; revision triage-2: 0 of 1 pods are available" {
		t.Errorf("message = %q", c.Message)
	}

	serve(t, ns, candidateName)
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "triage-1", "triage-2", 2)
	waitForReplicas(t, ns, candidateName, "triage-2", 2)
	waitForReplicas(t, ns, "triage", "triage-1", 3)
	serve(t, ns, "triage")
	serve(t, ns, candidateName)

	// The promoted revision replaces the stable one; the candidate's pods serve
	// until it has pods.
	current = waitForRollout(t, agent, kapv1alpha1.RolloutReplacing, "triage-2", "", 0)
	if current.Status.Rollout.ReplacedRevision != "triage-1" || current.Status.LatestRevision != 2 {
		t.Errorf("status = %+v", current.Status)
	}
	waitForReplicas(t, ns, "triage", "triage-2", 4)
	if err := get(t, ns, candidateName, &appsv1.Deployment{}); err != nil {
		t.Errorf("candidate deployment is gone before the stable one is updated: %v", err)
	}
	serve(t, ns, "triage")
	waitForAbsent(t, ns, candidateName, &appsv1.Deployment{})
	waitForRevision(t, ns, "triage-1", kapv1alpha1.RevisionSuperseded)
	waitForRevision(t, ns, "triage-2", kapv1alpha1.RevisionStable)

	// Pods of the replaced revision keep its grants until they end.
	if err := k8sClient.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "old"}}, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	current = waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-2", "", 0)
	if current.Status.Rollout.ReplacedRevision != "" {
		t.Errorf("rollout = %+v", current.Status.Rollout)
	}

	// Returning to the settings of an earlier stable revision is a rollback.
	updateAgent(t, agent, setImage("example.com/triage:1.0"))
	waitForReplicas(t, ns, "triage", "triage-1", 4)
	waitForRevision(t, ns, "triage-2", kapv1alpha1.RevisionSuperseded)

	// Without a rollout, the agent has no revisions.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Rollout = nil })
	waitForAbsent(t, ns, "triage-1", &kapv1alpha1.AgentRevision{})
	waitForAbsent(t, ns, "triage-2", &kapv1alpha1.AgentRevision{})
	waitForReplicas(t, ns, "triage", "", 4)
	eventually(t, "status without a rollout", func() error {
		a := &kapv1alpha1.Agent{}
		if err := get(t, ns, "triage", a); err != nil {
			return err
		}
		if a.Status.StableRevision != "" || a.Status.Rollout != nil || meta.FindStatusCondition(a.Status.Conditions, kapv1alpha1.ConditionRolledOut) != nil {
			return fmt.Errorf("status = %+v", a.Status)
		}
		return nil
	})
}

func TestRolloutRejection(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}}, Promotion: kapv1alpha1.RolloutPromotionManual}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)

	// A candidate whose pods do not start is rejected.
	updateAgent(t, agent, setImage("example.com/triage:broken"))
	waitForReplicas(t, ns, candidateName, "triage-2", 1)
	setDeploymentStatus(t, ns, candidateName, func(d *appsv1.Deployment) {
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: 1, UpdatedReplicas: 1, UnavailableReplicas: 1,
			Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded"}}}
	})
	current := waitForRollout(t, agent, kapv1alpha1.RolloutRejected, "triage-1", "", 0)
	if current.Status.Rollout.Revision != "triage-2" {
		t.Errorf("rollout = %+v, want the rejected revision", current.Status.Rollout)
	}
	if current.Status.Rollout.Message != "only 0 of 1 pods became available in time" {
		t.Errorf("message = %q", current.Status.Rollout.Message)
	}
	rev := waitForRevision(t, ns, "triage-2", kapv1alpha1.RevisionRejected)
	if rev.Status.RejectedAt == nil || rev.Status.Message == "" {
		t.Errorf("status = %+v", rev.Status)
	}
	waitForAbsent(t, ns, candidateName, &appsv1.Deployment{})
	waitForReplicas(t, ns, "triage", "triage-1", 1)
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionRolledOut, metav1.ConditionFalse, "Rejected")

	// A retry has a number of its own.
	updateAgent(t, agent, annotate(kapv1alpha1.AnnotationRetryRevision, "triage-2"))
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "triage-1", "triage-3", 1)
	serve(t, ns, candidateName)
	waitForRollout(t, agent, kapv1alpha1.RolloutAwaitingPromotion, "triage-1", "triage-3", 1)

	// An operator rejects it, and later promotes it after all.
	updateAgent(t, agent, annotate(kapv1alpha1.AnnotationRejectRevision, "triage-3"))
	waitForRollout(t, agent, kapv1alpha1.RolloutRejected, "triage-1", "", 0)
	waitForRevision(t, ns, "triage-3", kapv1alpha1.RevisionRejected)
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) {
		delete(a.Annotations, kapv1alpha1.AnnotationRejectRevision)
		a.Annotations[kapv1alpha1.AnnotationPromoteRevision] = "triage-3"
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-3", "", 0)
	rev = waitForRevision(t, ns, "triage-3", kapv1alpha1.RevisionStable)
	if rev.Status.RejectedAt != nil || rev.Status.Message != "" {
		t.Errorf("status of the promoted revision = %+v", rev.Status)
	}
	waitForReplicas(t, ns, "triage", "triage-3", 1)
}

func TestRevokedGrantsApplyAtOnce(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Tools = []kapv1alpha1.ToolAccess{{Server: "github"}, {Server: "jira"}}
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10, MinDuration: &metav1.Duration{Duration: time.Hour}}}}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)
	createRevisionPod(t, ns, "old", "triage-1")

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Tools = a.Spec.Tools[:1] })
	current := waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-2", "", 0)
	if current.Status.Rollout.ReplacedRevision != "" {
		t.Error("pods of the earlier revision keep the revoked grant")
	}

	// A step lasts at least its minimum duration.
	updateAgent(t, agent, setImage("example.com/triage:2.0"))
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "triage-2", "triage-3", 1)
	serve(t, ns, candidateName)
	eventually(t, "message about the duration", func() error {
		if err := get(t, ns, "triage", current); err != nil {
			return err
		}
		if m := current.Status.Rollout.Message; m != "the step lasts at least 1h0m0s" {
			return fmt.Errorf("message = %q", m)
		}
		return nil
	})
	// The candidate has a pod, but the stable revision keeps its only one.
	waitForReplicas(t, ns, "triage", "triage-2", 1)

	// Suspending scales both to zero.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Suspend = true })
	waitForReplicas(t, ns, "triage", "triage-2", 0)
	waitForReplicas(t, ns, candidateName, "triage-3", 0)
}

func TestTaskRollout(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Mode = kapv1alpha1.AgentModeTask
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 100}}, Promotion: kapv1alpha1.RolloutPromotionManual}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)
	createTask(t, ns, "before", "triage")
	job := &batchv1.Job{}
	eventually(t, "job", func() error { return get(t, ns, "before", job) })
	if got := job.Spec.Template.Labels[kapv1alpha1.LabelRevision]; got != "triage-1" {
		t.Errorf("revision of the pod = %q", got)
	}

	updateAgent(t, agent, setImage("example.com/triage:2.0"))
	waitForRollout(t, agent, kapv1alpha1.RolloutAwaitingPromotion, "triage-1", "triage-2", 1)
	task := createTask(t, ns, "during", "triage")
	eventually(t, "job", func() error { return get(t, ns, "during", job) })
	if job.Spec.Template.Labels[kapv1alpha1.LabelRevision] != "triage-2" || job.Spec.Template.Spec.Containers[0].Image != "example.com/triage:2.0" {
		t.Errorf("job runs %v with %s", job.Spec.Template.Labels, job.Spec.Template.Spec.Containers[0].Image)
	}
	if got := waitForTaskPhase(t, task, kapv1alpha1.AgentTaskPending, kapv1alpha1.ReasonJobCreated); got.Status.Revision != "triage-2" {
		t.Errorf("revision of the task = %q", got.Status.Revision)
	}
}

func TestRevisionHistoryLimit(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{HistoryLimit: ptr.To[int32](1)}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)
	for i := 2; i <= 4; i++ {
		updateAgent(t, agent, setImage(fmt.Sprintf("example.com/triage:%d.0", i)))
		waitForRollout(t, agent, kapv1alpha1.RolloutComplete, fmt.Sprintf("triage-%d", i), "", 0)
	}
	waitForAbsent(t, ns, "triage-1", &kapv1alpha1.AgentRevision{})
	waitForAbsent(t, ns, "triage-2", &kapv1alpha1.AgentRevision{})
	waitForRevision(t, ns, "triage-3", kapv1alpha1.RevisionSuperseded)

	// Revisions are immutable.
	rev := waitForRevision(t, ns, "triage-4", kapv1alpha1.RevisionStable)
	rev.Spec.Tools = []kapv1alpha1.ToolAccess{{Server: "github"}}
	if err := k8sClient.Update(context.Background(), rev); !apierrors.IsInvalid(err) {
		t.Errorf("changing a revision = %v, want Invalid", err)
	}
}

func TestRolloutPodShares(t *testing.T) {
	tests := []struct {
		replicas, weight, available int32
		candidate, stable           int32
	}{
		{1, 10, 0, 1, 1},
		{1, 10, 1, 1, 1},
		{1, 100, 0, 1, 1},
		{1, 100, 1, 1, 0},
		{4, 25, 1, 1, 3},
		{4, 50, 1, 2, 3},
		{10, 25, 3, 3, 7},
		{10, 100, 10, 10, 0},
		{0, 50, 0, 0, 0},
	}
	for _, tt := range tests {
		agent := managedAgent(kapv1alpha1.AgentModeService)
		agent.Spec.Replicas = ptr.To(tt.replicas)
		agent.Status.Rollout = &kapv1alpha1.RolloutStatus{Weight: tt.weight}
		if got := candidateReplicas(agent); got != tt.candidate {
			t.Errorf("candidate of %d pods at %d%% = %d, want %d", tt.replicas, tt.weight, got, tt.candidate)
		}
		if got := stableReplicas(agent, tt.available); got != tt.stable {
			t.Errorf("stable of %d pods at %d%% with %d available = %d, want %d", tt.replicas, tt.weight, tt.available, got, tt.stable)
		}
	}
}

func TestTaskShares(t *testing.T) {
	agent := managedAgent(kapv1alpha1.AgentModeTask)
	agent.Status = kapv1alpha1.AgentStatus{StableRevision: "triage-1", CandidateRevision: "triage-2", Rollout: &kapv1alpha1.RolloutStatus{Weight: 20}}
	n := 0
	for i := range 5000 {
		uid := types.UID(fmt.Sprintf("uid-%d", i))
		rev := taskRevision(agent, uid)
		if rev != taskRevision(agent, uid) {
			t.Fatal("the revision of a task changes")
		}
		if rev == "triage-2" {
			n++
		}
	}
	if n < 900 || n > 1100 {
		t.Errorf("%d of 5000 tasks run the candidate at 20%%", n)
	}
}

func setAnalysis(t *testing.T, ns, name string, a kapv1alpha1.RevisionAnalysis) {
	t.Helper()
	eventually(t, "analysis of "+name, func() error {
		rev := &kapv1alpha1.AgentRevision{}
		if err := get(t, ns, name, rev); err != nil {
			return err
		}
		original := rev.DeepCopy()
		a.ObservedAt = metav1.NewTime(time.Now().Add(time.Second))
		rev.Status.Analysis = &a
		return k8sClient.Status().Patch(context.Background(), rev, client.MergeFrom(original))
	})
}

func waitForMessage(t *testing.T, agent *kapv1alpha1.Agent, want string) {
	t.Helper()
	eventually(t, "message "+want, func() error {
		current := &kapv1alpha1.Agent{}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		if current.Status.Rollout == nil || current.Status.Rollout.Message != want {
			return fmt.Errorf("rollout = %+v", current.Status.Rollout)
		}
		return nil
	})
}

func TestRolloutGates(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Mode = kapv1alpha1.AgentModeTask
		a.Spec.Rollout = &kapv1alpha1.RolloutSpec{
			Steps:     []kapv1alpha1.RolloutStep{{Weight: 50, MinRuns: ptr.To[int32](10)}, {Weight: 100}},
			Gates:     []kapv1alpha1.RolloutGate{{Name: "errors", Measure: kapv1alpha1.MeasureErrorRate, Threshold: "5"}},
			Promotion: kapv1alpha1.RolloutPromotionManual,
		}
	})
	waitForRollout(t, agent, kapv1alpha1.RolloutComplete, "triage-1", "", 0)
	updateAgent(t, agent, setImage("example.com/triage:2.0"))
	waitForMessage(t, agent, "waiting for the analysis of the candidate's runs")

	passed := []kapv1alpha1.GateStatus{{Name: "errors", Result: kapv1alpha1.GatePassed}}
	setAnalysis(t, ns, "triage-2", kapv1alpha1.RevisionAnalysis{Step: 1, Runs: 4, StepRuns: 4, Gates: passed})
	waitForMessage(t, agent, "4 of 10 runs of the step have ended")
	setAnalysis(t, ns, "triage-2", kapv1alpha1.RevisionAnalysis{Step: 1, Runs: 10, StepRuns: 10,
		Gates: []kapv1alpha1.GateStatus{{Name: "errors", Result: kapv1alpha1.GatePending, Message: "the candidate has 10 of 12 runs"}}})
	waitForMessage(t, agent, "gate errors: the candidate has 10 of 12 runs")

	// The analysis of an earlier step does not end the next one.
	setAnalysis(t, ns, "triage-2", kapv1alpha1.RevisionAnalysis{Step: 1, Runs: 12, StepRuns: 12, Gates: passed})
	waitForRollout(t, agent, kapv1alpha1.RolloutProgressing, "triage-1", "triage-2", 2)
	waitForMessage(t, agent, "waiting for the analysis of the candidate's runs")
	setAnalysis(t, ns, "triage-2", kapv1alpha1.RevisionAnalysis{Step: 2, Runs: 13, StepRuns: 1, Gates: passed})
	waitForRollout(t, agent, kapv1alpha1.RolloutAwaitingPromotion, "triage-1", "triage-2", 2)

	// A gate that fails later still rejects the candidate.
	setAnalysis(t, ns, "triage-2", kapv1alpha1.RevisionAnalysis{Step: 2, Runs: 20, StepRuns: 8,
		Gates: []kapv1alpha1.GateStatus{{Name: "errors", Result: kapv1alpha1.GateFailed, Message: "the percentage of failed calls is 12, and must be at most 5"}}})
	current := waitForRollout(t, agent, kapv1alpha1.RolloutRejected, "triage-1", "", 0)
	if current.Status.Rollout.Message != "gate errors failed: the percentage of failed calls is 12, and must be at most 5" {
		t.Errorf("message = %q", current.Status.Rollout.Message)
	}
	if rev := waitForRevision(t, ns, "triage-2", kapv1alpha1.RevisionRejected); rev.Status.Analysis == nil {
		t.Error("the analysis of the rejected revision is lost")
	}
}
