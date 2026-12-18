package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func managedAgent(mode kapv1alpha1.AgentMode) *kapv1alpha1.Agent {
	return &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a"},
		Spec: kapv1alpha1.AgentSpec{
			Mode: mode,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "triage"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "agent",
					Image: "example.com/triage:1.0",
					Env:   []corev1.EnvVar{{Name: "LOG_LEVEL", Value: "info"}},
				}}},
			}},
		},
	}
}

func TestBoundedName(t *testing.T) {
	if got := boundedName("kap-agent-", "short"); got != "kap-agent-short" {
		t.Errorf("boundedName() = %q", got)
	}
	long := strings.Repeat("a", 80)
	got := boundedName("kap-agent-", long)
	if len(got) != maxNameLength {
		t.Errorf("len(boundedName()) = %d, want %d", len(got), maxNameLength)
	}
	if got == boundedName("kap-agent-", long+"b") {
		t.Error("different long names must produce different bounded names")
	}
}

func TestPodTemplate(t *testing.T) {
	agent := managedAgent(kapv1alpha1.AgentModeService)
	agent.Spec.Runtime = &kapv1alpha1.RuntimeSpec{RuntimeClassName: ptr.To("gvisor")}

	tpl := podTemplate(agent, map[string]string{"extra": "x"})
	if tpl.Labels[kapv1alpha1.LabelAgent] != "triage" || tpl.Labels["app"] != "triage" || tpl.Labels["extra"] != "x" {
		t.Errorf("labels = %v", tpl.Labels)
	}
	if tpl.Spec.ServiceAccountName != "kap-agent-triage" {
		t.Errorf("serviceAccountName = %q", tpl.Spec.ServiceAccountName)
	}
	if ptr.Deref(tpl.Spec.RuntimeClassName, "") != "gvisor" {
		t.Errorf("runtimeClassName = %v", tpl.Spec.RuntimeClassName)
	}
	if _, ok := agent.Spec.Workload.Template.Labels[kapv1alpha1.LabelAgent]; ok {
		t.Error("podTemplate mutated the agent spec")
	}
}

func TestPodTemplateKeepsExplicitServiceAccount(t *testing.T) {
	agent := managedAgent(kapv1alpha1.AgentModeService)
	agent.Spec.Workload.Template.Spec.ServiceAccountName = "custom"
	if tpl := podTemplate(agent, nil); tpl.Spec.ServiceAccountName != "custom" {
		t.Errorf("serviceAccountName = %q, want custom", tpl.Spec.ServiceAccountName)
	}
	if name, owned := effectiveServiceAccount(agent); name != "custom" || owned {
		t.Errorf("effectiveServiceAccount() = %q, %v", name, owned)
	}
}

func TestDesiredDeployment(t *testing.T) {
	agent := managedAgent(kapv1alpha1.AgentModeService)
	agent.Spec.Replicas = ptr.To[int32](3)
	if d := desiredDeployment(agent); *d.Spec.Replicas != 3 {
		t.Errorf("replicas = %d, want 3", *d.Spec.Replicas)
	}
	agent.Spec.Suspend = true
	if d := desiredDeployment(agent); *d.Spec.Replicas != 0 {
		t.Errorf("suspended replicas = %d, want 0", *d.Spec.Replicas)
	}
}

func TestDesiredTaskJob(t *testing.T) {
	agent := managedAgent(kapv1alpha1.AgentModeTask)
	agent.Spec.Limits = &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: 10 * time.Minute}}
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "task-1", Namespace: "team-a"},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: "triage", Input: "summarize ticket 42"},
	}
	job := desiredTaskJob(agent, task)
	if job.Spec.Template.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %q", job.Spec.Template.Spec.RestartPolicy)
	}
	if ptr.Deref(job.Spec.BackoffLimit, -1) != 0 {
		t.Errorf("backoffLimit = %v, want 0", job.Spec.BackoffLimit)
	}
	if ptr.Deref(job.Spec.ActiveDeadlineSeconds, 0) != 600 {
		t.Errorf("activeDeadlineSeconds = %v, want 600", job.Spec.ActiveDeadlineSeconds)
	}
	if job.Labels[kapv1alpha1.LabelAgentTask] != "task-1" || job.Spec.Template.Labels[kapv1alpha1.LabelAgentTask] != "task-1" {
		t.Error("task label missing")
	}
	env := job.Spec.Template.Spec.Containers[0].Env
	if len(env) != 2 || env[1].Name != kapv1alpha1.EnvTaskInput || env[1].Value != "summarize ticket 42" {
		t.Errorf("env = %v", env)
	}
	if len(agent.Spec.Workload.Template.Spec.Containers[0].Env) != 1 {
		t.Error("desiredTaskJob mutated the agent spec")
	}
}

func TestDesiredCronJob(t *testing.T) {
	agent := managedAgent(kapv1alpha1.AgentModeScheduled)
	agent.Spec.Schedule = &kapv1alpha1.ScheduleSpec{Cron: "*/15 * * * *"}
	agent.Spec.Suspend = true
	cj := desiredCronJob(agent)
	if cj.Spec.Schedule != "*/15 * * * *" || !ptr.Deref(cj.Spec.Suspend, false) {
		t.Errorf("cronjob spec = %+v", cj.Spec)
	}
	if cj.Spec.ConcurrencyPolicy != "Forbid" {
		t.Errorf("concurrencyPolicy = %q, want Forbid", cj.Spec.ConcurrencyPolicy)
	}
	if cj.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Error("scheduled runs must not restart in place")
	}
}

func TestPeriodBounds(t *testing.T) {
	// Wednesday 2026-12-16 15:04 UTC+7 is 08:04 UTC on the same day.
	ts := time.Date(2026, 12, 16, 15, 4, 0, 0, time.FixedZone("ICT", 7*3600))
	tests := []struct {
		period      kapv1alpha1.BudgetPeriod
		start, next string
	}{
		{kapv1alpha1.BudgetPeriodDaily, "2026-12-16", "2026-12-17"},
		{kapv1alpha1.BudgetPeriodWeekly, "2026-12-14", "2026-12-21"},
		{kapv1alpha1.BudgetPeriodMonthly, "2026-12-01", "2027-01-01"},
	}
	for _, tt := range tests {
		start, next := PeriodBounds(tt.period, ts)
		if start.Format(time.DateOnly) != tt.start || next.Format(time.DateOnly) != tt.next {
			t.Errorf("PeriodBounds(%s) = %s, %s; want %s, %s", tt.period, start, next, tt.start, tt.next)
		}
	}
}
