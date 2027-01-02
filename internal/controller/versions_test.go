package controller

import (
	"context"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

const earlierVersion = "kap.dev/v1alpha1"

// Manifests and clients of the earlier version keep working: objects are the same in
// both versions.
func TestEarlierAPIVersion(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	ctx := context.Background()

	desired := managedAgent(kapv1beta1.AgentModeService)
	desired.Namespace = ns
	desired.Spec.Replicas = ptr.To[int32](2)
	desired.Spec.Limits = &kapv1beta1.RunLimits{MaxSteps: ptr.To[int32](20)}
	fields, err := runtime.DefaultUnstructuredConverter.ToUnstructured(desired)
	if err != nil {
		t.Fatal(err)
	}
	agent := &unstructured.Unstructured{Object: fields}
	agent.SetAPIVersion(earlierVersion)
	agent.SetKind("Agent")
	if err := k8sClient.Create(ctx, agent); err != nil {
		t.Fatalf("creating an agent in the earlier version: %v", err)
	}

	current := &kapv1beta1.Agent{}
	if err := get(t, ns, desired.Name, current); err != nil {
		t.Fatalf("reading the agent in the current version: %v", err)
	}
	if got := ptr.Deref(current.Spec.Replicas, 0); got != 2 {
		t.Errorf("replicas = %d, want 2", got)
	}
	if current.Spec.Limits == nil || ptr.Deref(current.Spec.Limits.MaxSteps, 0) != 20 {
		t.Errorf("limits = %+v, want 20 steps", current.Spec.Limits)
	}
	eventually(t, "the deployment of the agent", func() error { return get(t, ns, desired.Name, &appsv1.Deployment{}) })

	updateAgent(t, current, func(a *kapv1beta1.Agent) { a.Spec.Limits.MaxSteps = ptr.To[int32](30) })
	eventually(t, "the change in the earlier version", func() error {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(agent), agent); err != nil {
			return err
		}
		if agent.GetAPIVersion() != earlierVersion {
			return fmt.Errorf("apiVersion = %s", agent.GetAPIVersion())
		}
		if steps, _, _ := unstructured.NestedInt64(agent.Object, "spec", "limits", "maxSteps"); steps != 30 {
			return fmt.Errorf("maxSteps = %d, want 30", steps)
		}
		if gen, _, _ := unstructured.NestedInt64(agent.Object, "status", "observedGeneration"); gen != agent.GetGeneration() {
			return fmt.Errorf("observedGeneration = %d, want %d", gen, agent.GetGeneration())
		}
		return nil
	})
}

// Objects that name their owner in another version are adopted as they are. Their next
// change corrects the reference.
func TestObjectsOwnedInAnotherAPIVersion(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	ctx := context.Background()
	agent := createAgent(t, ns, nil)

	d := &appsv1.Deployment{}
	eventually(t, "an owner in another version", func() error {
		if err := get(t, ns, agent.Name, d); err != nil {
			return err
		}
		if err := ownedBy(d, agent); err != nil {
			return err
		}
		d.OwnerReferences[0].APIVersion = earlierVersion
		return k8sClient.Update(ctx, d)
	})
	uid, template := d.UID, d.Spec.Template.DeepCopy()

	updateAgent(t, agent, func(a *kapv1beta1.Agent) { a.Spec.Replicas = ptr.To[int32](3) })
	eventually(t, "the deployment to follow its agent", func() error {
		if err := get(t, ns, agent.Name, d); err != nil {
			return err
		}
		if ptr.Deref(d.Spec.Replicas, 0) != 3 {
			return fmt.Errorf("replicas = %d, want 3", ptr.Deref(d.Spec.Replicas, 0))
		}
		return ownedBy(d, agent)
	})
	if d.UID != uid {
		t.Error("the deployment was replaced")
	}
	if d.Spec.Template.String() != template.String() {
		t.Errorf("the pod template changed, which restarts the agent:\n%s\n%s", template, &d.Spec.Template)
	}
}

// ownedBy checks that obj names its only owner in the current version.
func ownedBy(obj, owner metav1.Object) error {
	refs := obj.GetOwnerReferences()
	if len(refs) != 1 || !metav1.IsControlledBy(obj, owner) {
		return fmt.Errorf("owners = %+v, want %s once", refs, owner.GetName())
	}
	if want := kapv1beta1.GroupVersion.String(); refs[0].APIVersion != want {
		return fmt.Errorf("owner in version %s, want %s", refs[0].APIVersion, want)
	}
	return nil
}
