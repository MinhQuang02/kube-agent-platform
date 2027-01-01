package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func createAgent(t *testing.T, ns string, mutate func(*kapv1alpha1.Agent)) *kapv1alpha1.Agent {
	t.Helper()
	agent := managedAgent(kapv1alpha1.AgentModeService)
	agent.Namespace = ns
	if mutate != nil {
		mutate(agent)
	}
	if err := k8sClient.Create(context.Background(), agent); err != nil {
		t.Fatalf("creating agent: %v", err)
	}
	return agent
}

func updateAgent(t *testing.T, agent *kapv1alpha1.Agent, mutate func(*kapv1alpha1.Agent)) {
	t.Helper()
	eventually(t, "agent update", func() error {
		current := &kapv1alpha1.Agent{}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		mutate(current)
		return k8sClient.Update(context.Background(), current)
	})
}

func conditionStatus(conds []metav1.Condition, condType string) (metav1.ConditionStatus, string) {
	c := meta.FindStatusCondition(conds, condType)
	if c == nil {
		return "", ""
	}
	return c.Status, c.Reason
}

func waitForAgentCondition(t *testing.T, agent *kapv1alpha1.Agent, condType string, want metav1.ConditionStatus, wantReason string) *kapv1alpha1.Agent {
	t.Helper()
	current := &kapv1alpha1.Agent{}
	eventually(t, fmt.Sprintf("agent condition %s=%s", condType, want), func() error {
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		status, reason := conditionStatus(current.Status.Conditions, condType)
		if status != want || (wantReason != "" && reason != wantReason) {
			return fmt.Errorf("condition %s is %q (%s)", condType, status, reason)
		}
		if current.Status.ObservedGeneration != current.Generation {
			return fmt.Errorf("observed generation %d, want %d", current.Status.ObservedGeneration, current.Generation)
		}
		return nil
	})
	return current
}

// waitForAgentMessage waits for the message of a condition, which can change while the
// status and the reason stay the same.
func waitForAgentMessage(t *testing.T, agent *kapv1alpha1.Agent, condType, want string) {
	t.Helper()
	eventually(t, fmt.Sprintf("the message of agent condition %s", condType), func() error {
		current := &kapv1alpha1.Agent{}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		if c := meta.FindStatusCondition(current.Status.Conditions, condType); c == nil || c.Message != want {
			return fmt.Errorf("condition = %+v, want the message %q", c, want)
		}
		return nil
	})
}

// setAvailable reports the Deployment of an agent as available or not, in place of
// the Deployment controller, which the test environment does not run.
func setAvailable(t *testing.T, agent *kapv1alpha1.Agent, status corev1.ConditionStatus) {
	t.Helper()
	eventually(t, "the availability of deployment "+agent.Name, func() error {
		d := &appsv1.Deployment{}
		if err := get(t, agent.Namespace, agent.Name, d); err != nil {
			return err
		}
		d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: status}}
		return k8sClient.Status().Update(context.Background(), d)
	})
}

func get(t *testing.T, ns, name string, obj client.Object) error {
	t.Helper()
	return k8sClient.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, obj)
}

func waitForAbsent(t *testing.T, ns, name string, obj client.Object) {
	t.Helper()
	eventually(t, fmt.Sprintf("%T %s to be deleted", obj, name), func() error {
		err := get(t, ns, name, obj)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("still exists")
	})
}

func TestAgentServiceLifecycle(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Replicas = ptr.To[int32](2)
		a.Spec.Runtime = &kapv1alpha1.RuntimeSpec{RuntimeClassName: ptr.To("gvisor")}
	})

	deploy := &appsv1.Deployment{}
	eventually(t, "deployment", func() error { return get(t, ns, agent.Name, deploy) })
	if *deploy.Spec.Replicas != 2 {
		t.Errorf("replicas = %d, want 2", *deploy.Spec.Replicas)
	}
	if deploy.Spec.Selector.MatchLabels[kapv1alpha1.LabelAgent] != agent.Name {
		t.Errorf("selector = %v", deploy.Spec.Selector)
	}
	pod := deploy.Spec.Template.Spec
	if pod.ServiceAccountName != "kap-agent-triage" || ptr.Deref(pod.RuntimeClassName, "") != "gvisor" {
		t.Errorf("pod spec identity/runtime = %q/%v", pod.ServiceAccountName, pod.RuntimeClassName)
	}
	if ref := metav1.GetControllerOf(deploy); ref == nil || ref.Kind != "Agent" || ref.Name != agent.Name {
		t.Errorf("controller reference = %v", ref)
	}
	if err := get(t, ns, "kap-agent-triage", &corev1.ServiceAccount{}); err != nil {
		t.Errorf("service account: %v", err)
	}

	// The agent is ready while its Deployment is available.
	waitForAgentMessage(t, agent, kapv1alpha1.ConditionReady, "0 of 2 pods of the Deployment are available")
	setAvailable(t, agent, corev1.ConditionTrue)
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionTrue, kapv1alpha1.ReasonReconciled)
	setAvailable(t, agent, corev1.ConditionFalse)
	current := waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionFalse, kapv1alpha1.ReasonWaitingForPods)
	if current.Status.Workload == nil || current.Status.Workload.Kind != "Deployment" {
		t.Errorf("status.workload = %v", current.Status.Workload)
	}
	if current.Status.ServiceAccountName != "kap-agent-triage" {
		t.Errorf("status.serviceAccountName = %q", current.Status.ServiceAccountName)
	}

	// Scaling the agent, by hand or by an autoscaler, scales its Deployment.
	if current.Status.Selector != "kap.dev/agent="+agent.Name {
		t.Errorf("status.selector = %q", current.Status.Selector)
	}
	scale := &autoscalingv1.Scale{}
	if err := k8sClient.SubResource("scale").Get(context.Background(), agent, scale); err != nil {
		t.Fatal(err)
	}
	if scale.Spec.Replicas != 2 || scale.Status.Selector != current.Status.Selector {
		t.Errorf("scale = %+v", scale)
	}
	scale.Spec.Replicas = 3
	if err := k8sClient.SubResource("scale").Update(context.Background(), agent, client.WithSubResourceBody(scale)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "scaled deployment", func() error {
		if err := get(t, ns, agent.Name, deploy); err != nil {
			return err
		}
		if *deploy.Spec.Replicas != 3 {
			return fmt.Errorf("replicas = %d", *deploy.Spec.Replicas)
		}
		return nil
	})

	// Suspending scales the workload to zero.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Suspend = true })
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionSuspended, metav1.ConditionTrue, kapv1alpha1.ReasonSuspended)
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionTrue, kapv1alpha1.ReasonReconciled)
	eventually(t, "deployment scaled to zero", func() error {
		if err := get(t, ns, agent.Name, deploy); err != nil {
			return err
		}
		if *deploy.Spec.Replicas != 0 {
			return fmt.Errorf("replicas = %d", *deploy.Spec.Replicas)
		}
		return nil
	})

	// Quarantine creates a deny-all NetworkPolicy, lifting it removes the policy.
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) {
		a.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{Reason: "suspicious egress"}
	})
	np := &networkingv1.NetworkPolicy{}
	eventually(t, "quarantine policy", func() error { return get(t, ns, "kap-quarantine-triage", np) })
	if len(np.Spec.PolicyTypes) != 2 || len(np.Spec.Ingress) != 0 || len(np.Spec.Egress) != 0 {
		t.Errorf("quarantine policy is not deny-all: %+v", np.Spec)
	}
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionQuarantined, metav1.ConditionTrue, kapv1alpha1.ReasonQuarantined)
	updateAgent(t, agent, func(a *kapv1alpha1.Agent) { a.Spec.Quarantine = nil })
	waitForAbsent(t, ns, "kap-quarantine-triage", &networkingv1.NetworkPolicy{})
}

func TestAgentModeChangeRemovesStaleWorkload(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, nil)
	eventually(t, "deployment", func() error { return get(t, ns, agent.Name, &appsv1.Deployment{}) })

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) {
		a.Spec.Mode = kapv1alpha1.AgentModeScheduled
		a.Spec.Schedule = &kapv1alpha1.ScheduleSpec{Cron: "0 * * * *"}
		a.Spec.Limits = &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: 5 * time.Minute}}
	})
	waitForAbsent(t, ns, agent.Name, &appsv1.Deployment{})
	cj := &batchv1.CronJob{}
	eventually(t, "cronjob", func() error { return get(t, ns, agent.Name, cj) })
	if ptr.Deref(cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds, 0) != 300 {
		t.Errorf("activeDeadlineSeconds = %v, want 300", cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds)
	}

	updateAgent(t, agent, func(a *kapv1alpha1.Agent) {
		a.Spec.Mode = kapv1alpha1.AgentModeTask
		a.Spec.Schedule = nil
	})
	waitForAbsent(t, ns, agent.Name, &batchv1.CronJob{})
	current := waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionTrue, "")
	if current.Status.Workload != nil {
		t.Errorf("task agent reports workload %v", current.Status.Workload)
	}
}

func TestAgentAttachModeManagesNoWorkload(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Name = "attached"
		a.Spec.Workload = kapv1alpha1.AgentWorkload{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "existing"}},
		}
	})
	current := waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionTrue, "")
	if current.Status.ServiceAccountName != "" || current.Status.Workload != nil {
		t.Errorf("attached agent status = %+v", current.Status)
	}
	if err := get(t, ns, "attached", &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Errorf("attached agent has a deployment: %v", err)
	}
	if err := get(t, ns, "kap-agent-attached", &corev1.ServiceAccount{}); !apierrors.IsNotFound(err) {
		t.Errorf("attached agent has a service account: %v", err)
	}
}

func TestAgentReportsMissingReferences(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1alpha1.Agent) {
		a.Spec.Models = []kapv1alpha1.ModelAccess{{Provider: "openai"}}
	})
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionFalse, kapv1alpha1.ReasonInvalidReferences)

	provider := &kapv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: ns},
		Spec:       kapv1alpha1.ModelProviderSpec{Type: kapv1alpha1.ProviderTypeOpenAI},
	}
	if err := k8sClient.Create(context.Background(), provider); err != nil {
		t.Fatal(err)
	}
	setAvailable(t, agent, corev1.ConditionTrue)
	waitForAgentCondition(t, agent, kapv1alpha1.ConditionReady, metav1.ConditionTrue, kapv1alpha1.ReasonReconciled)
}

func TestAgentValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	tests := []struct {
		name   string
		mutate func(*kapv1alpha1.Agent)
	}{
		{"template and selector", func(a *kapv1alpha1.Agent) {
			a.Spec.Workload.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
		}},
		{"neither template nor selector", func(a *kapv1alpha1.Agent) { a.Spec.Workload.Template = nil }},
		{"scheduled without schedule", func(a *kapv1alpha1.Agent) { a.Spec.Mode = kapv1alpha1.AgentModeScheduled }},
		{"replicas for task", func(a *kapv1alpha1.Agent) {
			a.Spec.Mode = kapv1alpha1.AgentModeTask
			a.Spec.Replicas = ptr.To[int32](2)
		}},
		{"rollout of a scheduled agent", func(a *kapv1alpha1.Agent) {
			a.Spec.Mode = kapv1alpha1.AgentModeScheduled
			a.Spec.Schedule = &kapv1alpha1.ScheduleSpec{Cron: "0 * * * *"}
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{}
		}},
		{"rollout of an attached agent", func(a *kapv1alpha1.Agent) {
			a.Spec.Workload = kapv1alpha1.AgentWorkload{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}}
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{}
		}},
		{"rollout step without weight", func(a *kapv1alpha1.Agent) {
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{}}}
		}},
		{"gate without a condition", func(a *kapv1alpha1.Agent) {
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}}, Gates: []kapv1alpha1.RolloutGate{{Name: "a", Measure: kapv1alpha1.MeasureErrorRate}}}
		}},
		{"score gate without a score", func(a *kapv1alpha1.Agent) {
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}}, Gates: []kapv1alpha1.RolloutGate{{Name: "a", Measure: kapv1alpha1.MeasureScore, Threshold: "0.8"}}}
		}},
		{"score of another measure", func(a *kapv1alpha1.Agent) {
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}}, Gates: []kapv1alpha1.RolloutGate{{Name: "a", Measure: kapv1alpha1.MeasureErrorRate, Score: "helpful", Threshold: "1"}}}
		}},
		{"score threshold above 1", func(a *kapv1alpha1.Agent) {
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Steps: []kapv1alpha1.RolloutStep{{Weight: 10}}, Gates: []kapv1alpha1.RolloutGate{{Name: "a", Measure: kapv1alpha1.MeasureScore, Score: "helpful", Threshold: "80"}}}
		}},
		{"gates without steps", func(a *kapv1alpha1.Agent) {
			a.Spec.Rollout = &kapv1alpha1.RolloutSpec{Gates: []kapv1alpha1.RolloutGate{{Name: "a", Measure: kapv1alpha1.MeasureErrorRate, Threshold: "1"}}}
		}},
		{"invalid money", func(a *kapv1alpha1.Agent) {
			a.Spec.Limits = &kapv1alpha1.RunLimits{MaxCost: ptr.To(kapv1alpha1.Money("1.2345678"))}
		}},
		{"invalid egress host", func(a *kapv1alpha1.Agent) {
			a.Spec.Egress = &kapv1alpha1.EgressSpec{AllowedHosts: []string{"https://example.com"}}
		}},
		{"SLO target of 100", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{{Name: "a", Indicator: kapv1alpha1.SLIDenials, Target: "100"}}
		}},
		{"SLO target of 0", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{{Name: "a", Indicator: kapv1alpha1.SLIDenials, Target: "0.0"}}
		}},
		{"latency SLO without threshold", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{{Name: "a", Indicator: kapv1alpha1.SLILatency, Target: "99"}}
		}},
		{"latency SLO threshold between buckets", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{{Name: "a", Indicator: kapv1alpha1.SLILatency, Target: "99", Threshold: "3s"}}
		}},
		{"threshold on an availability SLO", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{{Name: "a", Indicator: kapv1alpha1.SLIAvailability, Target: "99", Threshold: "1s"}}
		}},
		{"operation on a denials SLO", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{{Name: "a", Indicator: kapv1alpha1.SLIDenials, Target: "99",
				Operation: kapv1alpha1.StepKindToolCall}}
		}},
		{"duplicate SLO names", func(a *kapv1alpha1.Agent) {
			a.Spec.SLOs = []kapv1alpha1.ServiceLevelObjective{
				{Name: "a", Indicator: kapv1alpha1.SLIDenials, Target: "99"},
				{Name: "a", Indicator: kapv1alpha1.SLIToolErrors, Target: "99"},
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := managedAgent(kapv1alpha1.AgentModeService)
			agent.Namespace = ns
			tt.mutate(agent)
			err := k8sClient.Create(context.Background(), agent)
			if !apierrors.IsInvalid(err) {
				t.Fatalf("Create() error = %v, want Invalid", err)
			}
		})
	}
}
