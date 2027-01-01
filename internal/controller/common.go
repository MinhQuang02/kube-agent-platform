// Package controller contains the reconcilers of the platform's custom resources.
package controller

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

// FieldOwner is the server-side apply field manager of the controller.
const FieldOwner = "kap-controller"

// apply creates or updates obj with server-side apply. obj must have its
// TypeMeta set. Applying only the fields the controller manages avoids update
// loops caused by fields that the API server defaults.
func apply(ctx context.Context, c client.Client, obj client.Object) error {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return fmt.Errorf("converting %T to unstructured: %w", obj, err)
	}
	u := &unstructured.Unstructured{Object: content}
	unstructured.RemoveNestedField(u.Object, "status")
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(FieldOwner), client.ForceOwnership); err != nil {
		return fmt.Errorf("applying %s %s/%s: %w", u.GetKind(), u.GetNamespace(), u.GetName(), err)
	}
	return nil
}

// storedVersion is the version in which the API server stores the resources of kap.dev.
const storedVersion = "v1alpha1"

// setOwner makes owner, a resource of kap.dev, the controller of obj. The reference names
// the stored version, which the release before this one serves too: if that release is
// restored, neither its controller nor the garbage collector can resolve an owner in a
// version that is no longer served.
func setOwner(owner metav1.Object, obj client.Object, scheme *runtime.Scheme) error {
	if err := controllerutil.SetControllerReference(owner, obj, scheme); err != nil {
		return err
	}
	refs := obj.GetOwnerReferences()
	for i := range refs {
		if refs[i].UID == owner.GetUID() {
			refs[i].APIVersion = kapv1beta1.GroupVersion.Group + "/" + storedVersion
		}
	}
	obj.SetOwnerReferences(refs)
	return nil
}

// deleteIfOwned deletes obj if it exists and is controlled by owner.
func deleteIfOwned(ctx context.Context, c client.Client, owner metav1.Object, obj client.Object) error {
	if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	ref := metav1.GetControllerOf(obj)
	if ref == nil || ref.UID != owner.GetUID() {
		return nil
	}
	return client.IgnoreNotFound(c.Delete(ctx, obj, client.PropagationPolicy(metav1.DeletePropagationBackground)))
}

// setCondition sets a condition with the given generation.
func setCondition(conds *[]metav1.Condition, generation int64, condType string, status bool, reason, message string) {
	s := metav1.ConditionFalse
	if status {
		s = metav1.ConditionTrue
	}
	meta.SetStatusCondition(conds, metav1.Condition{
		Type:               condType,
		Status:             s,
		ObservedGeneration: generation,
		Reason:             reason,
		Message:            message,
	})
}

// labelsOrLifecycleChanged filters watched objects to creations, deletions and
// label changes, which are the only events that change selector matches.
func labelsOrLifecycleChanged() builder.WatchesOption {
	return builder.WithPredicates(predicate.LabelChangedPredicate{})
}
