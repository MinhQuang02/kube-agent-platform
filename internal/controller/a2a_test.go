package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

func TestAgentReportsUncallableAgents(t *testing.T) {
	requireEnvtest(t)
	callerNS, calleeNS := newNamespace(t), newNamespace(t)
	caller := createAgent(t, callerNS, func(a *kapv1alpha1.Agent) {
		a.Name = "planner"
		a.Spec.Agents = []kapv1alpha1.AgentAccess{{Agent: "researcher", Namespace: calleeNS}}
	})
	waitForAgentCondition(t, caller, kapv1alpha1.ConditionReady, metav1.ConditionFalse, kapv1alpha1.ReasonInvalidReferences)

	// An agent that serves A2A admits only its own namespace by default.
	callee := createAgent(t, calleeNS, func(a *kapv1alpha1.Agent) {
		a.Name = "researcher"
		a.Spec.A2A = &kapv1alpha1.A2ASpec{URL: "http://researcher:8080"}
	})
	setAvailable(t, caller, corev1.ConditionTrue)
	setAvailable(t, callee, corev1.ConditionTrue)
	waitForAgentCondition(t, callee, kapv1alpha1.ConditionReady, metav1.ConditionTrue, "")
	waitForAgentCondition(t, caller, kapv1alpha1.ConditionReady, metav1.ConditionFalse, kapv1alpha1.ReasonInvalidReferences)

	updateAgent(t, callee, func(a *kapv1alpha1.Agent) {
		a.Spec.A2A.Callers = []kapv1alpha1.A2ACaller{{Namespace: callerNS, Agent: "planner"}}
	})
	waitForAgentCondition(t, caller, kapv1alpha1.ConditionReady, metav1.ConditionTrue, "")
}

func TestA2AValidation(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	create := func(name string, mutate func(*kapv1alpha1.Agent)) error {
		a := managedAgent(kapv1alpha1.AgentModeService)
		a.Name, a.Namespace = name, ns
		mutate(a)
		return k8sClient.Create(context.Background(), a)
	}
	for name, url := range map[string]string{
		"host": "http://researcher", "port": "http://researcher.team-a.svc:8080", "path": "https://agents.example.com/researcher/",
	} {
		t.Run("accepts a URL with a "+name, func(t *testing.T) {
			if err := create("valid-"+name, func(a *kapv1alpha1.Agent) { a.Spec.A2A = &kapv1alpha1.A2ASpec{URL: url} }); err != nil {
				t.Errorf("Create() error = %v", err)
			}
		})
	}
	for name, mutate := range map[string]func(*kapv1alpha1.Agent){
		"a URL without a host":  func(a *kapv1alpha1.Agent) { a.Spec.A2A = &kapv1alpha1.A2ASpec{URL: "http:///rpc"} },
		"a URL with a query":    func(a *kapv1alpha1.Agent) { a.Spec.A2A = &kapv1alpha1.A2ASpec{URL: "http://researcher?x=1"} },
		"a URL of other scheme": func(a *kapv1alpha1.Agent) { a.Spec.A2A = &kapv1alpha1.A2ASpec{URL: "grpc://researcher"} },
		"a task agent": func(a *kapv1alpha1.Agent) {
			a.Spec.Mode = kapv1alpha1.AgentModeTask
			a.Spec.A2A = &kapv1alpha1.A2ASpec{URL: "http://researcher"}
		},
		"the same agent twice": func(a *kapv1alpha1.Agent) {
			a.Spec.Agents = []kapv1alpha1.AgentAccess{{Agent: "researcher"}, {Agent: "researcher", Namespace: "other"}}
		},
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			if err := create("invalid", mutate); !apierrors.IsInvalid(err) {
				t.Errorf("Create() error = %v, want Invalid", err)
			}
		})
	}
}

func TestA2AAdmits(t *testing.T) {
	var none *kapv1alpha1.A2ASpec
	open := &kapv1alpha1.A2ASpec{}
	listed := &kapv1alpha1.A2ASpec{Callers: []kapv1alpha1.A2ACaller{{Agent: "planner"}, {Namespace: "team-b"}, {Namespace: "team-c", Agent: "auditor"}}}
	for _, tt := range []struct {
		name             string
		spec             *kapv1alpha1.A2ASpec
		namespace, agent string
		want             bool
	}{
		{"agent without A2A", none, "team-a", "planner", false},
		{"own namespace by default", open, "team-a", "planner", true},
		{"other namespace by default", open, "team-b", "planner", false},
		{"listed agent", listed, "team-a", "planner", true},
		{"unlisted agent of the own namespace", listed, "team-a", "writer", false},
		{"any agent of a listed namespace", listed, "team-b", "writer", true},
		{"listed agent of another namespace", listed, "team-c", "auditor", true},
		{"namesake of a listed agent", listed, "team-c", "planner", false},
	} {
		if got := tt.spec.Admits("team-a", tt.namespace, tt.agent); got != tt.want {
			t.Errorf("%s: Admits() = %v, want %v", tt.name, got, tt.want)
		}
	}
}
