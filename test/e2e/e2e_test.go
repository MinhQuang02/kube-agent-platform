//go:build e2e

// Package e2e contains end-to-end tests that run against a cluster with the
// platform installed, selected by the current kubeconfig context.
package e2e

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
)

const (
	pauseImage   = "registry.k8s.io/pause:3.10"
	busyboxImage = "busybox:1.38"
	timeout      = 3 * time.Minute
	interval     = 2 * time.Second
)

var (
	c         client.Client
	clientset kubernetes.Interface
)

func TestMain(m *testing.M) {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kapv1alpha1.AddToScheme(scheme))
	cfg, err := ctrl.GetConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "loading kubeconfig: %v\n", err)
		os.Exit(1)
	}
	watching, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating client: %v\n", err)
		os.Exit(1)
	}
	c = interceptor.NewClient(watching, interceptor.Funcs{Create: createInRuntimeClass})
	clientset, err = kubernetes.NewForConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating clientset: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// createInRuntimeClass creates an object. Agents run with the RuntimeClass that
// AGENT_RUNTIME_CLASS names, so that the tests also cover sandboxed runtimes.
func createInRuntimeClass(ctx context.Context, w client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
	agent, ok := obj.(*kapv1alpha1.Agent)
	if class := os.Getenv("AGENT_RUNTIME_CLASS"); ok && class != "" && agent.Spec.Workload.Template != nil {
		if agent.Spec.Runtime == nil {
			agent.Spec.Runtime = &kapv1alpha1.RuntimeSpec{}
		}
		agent.Spec.Runtime.RuntimeClassName = &class
	}
	return w.Create(ctx, obj, opts...)
}

func namespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "kap-e2e-"}}
	if err := c.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			dumpNamespace(t, ns.Name)
		}
		_ = c.Delete(context.Background(), ns)
	})
	return ns.Name
}

func dumpNamespace(t *testing.T, ns string) {
	agents := &kapv1alpha1.AgentList{}
	if err := c.List(context.Background(), agents, client.InNamespace(ns)); err == nil {
		for i := range agents.Items {
			t.Logf("agent %s status: %+v", agents.Items[i].Name, agents.Items[i].Status)
		}
	}
	tasks := &kapv1alpha1.AgentTaskList{}
	if err := c.List(context.Background(), tasks, client.InNamespace(ns)); err == nil {
		for i := range tasks.Items {
			t.Logf("task %s status: %+v", tasks.Items[i].Name, tasks.Items[i].Status)
		}
	}
}

func eventually(t *testing.T, what string, check func(ctx context.Context) error) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(timeout)
	var err error
	for time.Now().Before(deadline) {
		if err = check(ctx); err == nil {
			return
		}
		time.Sleep(interval)
	}
	t.Fatalf("timed out waiting for %s: %v", what, err)
}

func container(image string, command ...string) corev1.Container {
	return corev1.Container{
		Name:    "agent",
		Image:   image,
		Command: command,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			RunAsNonRoot:             ptr.To(true),
			RunAsUser:                ptr.To[int64](65532),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
	}
}

func TestServiceAgent(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "service", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode:     kapv1alpha1.AgentModeService,
			Replicas: ptr.To[int32](1),
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{container(pauseImage)}},
			}},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}

	eventually(t, "deployment to become available", func(ctx context.Context) error {
		d := &appsv1.Deployment{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "service"}, d); err != nil {
			return err
		}
		if d.Status.AvailableReplicas != 1 {
			return fmt.Errorf("available replicas = %d", d.Status.AvailableReplicas)
		}
		return nil
	})
	eventually(t, "agent to report its running pod", func(ctx context.Context) error {
		current := &kapv1alpha1.Agent{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		if !meta.IsStatusConditionTrue(current.Status.Conditions, kapv1alpha1.ConditionReady) {
			return fmt.Errorf("agent not ready: %+v", current.Status.Conditions)
		}
		if current.Status.Pods != 1 {
			return fmt.Errorf("pods = %d", current.Status.Pods)
		}
		return nil
	})

	// Quarantine isolates the agent's pods with a deny-all NetworkPolicy.
	eventually(t, "quarantine update", func(ctx context.Context) error {
		current := &kapv1alpha1.Agent{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		current.Spec.Quarantine = &kapv1alpha1.QuarantineSpec{Reason: "e2e"}
		return c.Update(ctx, current)
	})
	eventually(t, "quarantine network policy", func(ctx context.Context) error {
		return c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "kap-quarantine-service"}, &networkingv1.NetworkPolicy{})
	})

	// Suspending scales the agent to zero pods.
	eventually(t, "suspend update", func(ctx context.Context) error {
		current := &kapv1alpha1.Agent{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		current.Spec.Suspend = true
		return c.Update(ctx, current)
	})
	eventually(t, "agent to have no pods", func(ctx context.Context) error {
		current := &kapv1alpha1.Agent{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(agent), current); err != nil {
			return err
		}
		if current.Status.Pods != 0 {
			return fmt.Errorf("pods = %d", current.Status.Pods)
		}
		return nil
	})
}

func TestTaskAgent(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	agent := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode: kapv1alpha1.AgentModeTask,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					container(busyboxImage, "sh", "-c", `test -n "$KAP_TASK_INPUT" && echo "$KAP_TASK_INPUT"`),
				}},
			}},
			Limits: &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: 2 * time.Minute}},
		},
	}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	task := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "echo", Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: "worker", Input: "hello from e2e"},
	}
	if err := c.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	eventually(t, "task to succeed", func(ctx context.Context) error {
		current := &kapv1alpha1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(task), current); err != nil {
			return err
		}
		if current.Status.Phase != kapv1alpha1.AgentTaskSucceeded {
			return fmt.Errorf("phase = %q, message = %q", current.Status.Phase, current.Status.Message)
		}
		if current.Status.RunID == "" {
			return fmt.Errorf("run ID not recorded")
		}
		return nil
	})

	// A task that outlives the agent's maximum run duration is terminated.
	sleeper := &kapv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "sleeper", Namespace: ns},
		Spec: kapv1alpha1.AgentSpec{
			Mode: kapv1alpha1.AgentModeTask,
			Workload: kapv1alpha1.AgentWorkload{Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{container(busyboxImage, "sleep", "600")}},
			}},
			Limits: &kapv1alpha1.RunLimits{MaxDuration: &metav1.Duration{Duration: 5 * time.Second}},
		},
	}
	if err := c.Create(ctx, sleeper); err != nil {
		t.Fatal(err)
	}
	slow := &kapv1alpha1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "slow", Namespace: ns},
		Spec:       kapv1alpha1.AgentTaskSpec{Agent: "sleeper"},
	}
	if err := c.Create(ctx, slow); err != nil {
		t.Fatal(err)
	}
	eventually(t, "slow task to be terminated", func(ctx context.Context) error {
		current := &kapv1alpha1.AgentTask{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(slow), current); err != nil {
			return err
		}
		if current.Status.Phase != kapv1alpha1.AgentTaskTerminated {
			return fmt.Errorf("phase = %q", current.Status.Phase)
		}
		return nil
	})
}

func TestAgentPolicyValidation(t *testing.T) {
	ns := namespace(t)
	ctx := context.Background()
	p := &kapv1alpha1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "broken", Namespace: ns},
		Spec: kapv1alpha1.AgentPolicySpec{Rules: []kapv1alpha1.PolicyRule{
			{Name: "bad", Action: kapv1alpha1.RuleActionDeny, When: "request.tool.name =="},
		}},
	}
	if err := c.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	eventually(t, "policy to be rejected", func(ctx context.Context) error {
		current := &kapv1alpha1.AgentPolicy{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(p), current); err != nil {
			return err
		}
		cond := meta.FindStatusCondition(current.Status.Conditions, kapv1alpha1.ConditionReady)
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != kapv1alpha1.ReasonPolicyInvalid {
			return fmt.Errorf("ready condition = %+v", cond)
		}
		return nil
	})
}
