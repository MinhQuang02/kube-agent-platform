package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,resourceNames=agents.kap.dev;agentrevisions.kap.dev;agenttasks.kap.dev;agentpolicies.kap.dev;agentbudgets.kap.dev;modelproviders.kap.dev;toolservers.kap.dev;identityproviders.kap.dev,verbs=get
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions/status,resourceNames=agents.kap.dev;agentrevisions.kap.dev;agenttasks.kap.dev;agentpolicies.kap.dev;agentbudgets.kap.dev;modelproviders.kap.dev;toolservers.kap.dev;identityproviders.kap.dev,verbs=update
// +kubebuilder:rbac:groups=kap.dev,resources=agentrevisions,verbs=patch

// migrationPageSize bounds how many objects are read at once.
const migrationPageSize = 200

var crdGVK = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}

// migratedResources are the resources of kap.dev.
var migratedResources = []string{
	"agents", "agentrevisions", "agenttasks", "agentpolicies", "agentbudgets",
	"modelproviders", "toolservers", "identityproviders",
}

// ownedKinds are the objects that name an owner of kap.dev and that the controller does not
// apply again: those of finished tasks, and revisions, which never change.
var ownedKinds = []schema.GroupVersionKind{
	kapv1beta1.GroupVersion.WithKind("AgentRevision"),
	{Group: "batch", Version: "v1", Kind: "Job"},
	{Group: "extensions.agents.x-k8s.io", Version: "v1beta1", Kind: "SandboxClaim"},
}

// StorageMigrator moves the resources of kap.dev to the version in which their definitions
// store them, and the references to their owners to the current version. A version can only
// be removed from the API once neither is left in it.
//
// The API server stores an object in the new version when it is next written. The migrator
// writes each one without changing it, and then removes the earlier versions from the stored
// versions of the definition.
type StorageMigrator struct {
	// Client is not cached: the migrator reads every object once.
	Client client.Client
	// Delay is how long to wait before the migration, so that every API server follows the
	// definitions that were installed with this release.
	Delay time.Duration
	// RetryInterval is how long to wait after a failure.
	RetryInterval time.Duration
}

// Start migrates the objects once. It implements manager.Runnable and runs on the leader.
func (m *StorageMigrator) Start(ctx context.Context) error {
	log := ctrl.Log.WithName("storage-migration")
	for wait := m.Delay; ; wait = m.RetryInterval {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		err := m.Migrate(ctrl.LoggerInto(ctx, log))
		if err == nil {
			return nil
		}
		log.Error(err, "migrating the stored resources failed", "retryAfter", m.RetryInterval.String())
	}
}

// Migrate moves the objects of all resources, and the references to their owners.
func (m *StorageMigrator) Migrate(ctx context.Context) error {
	var errs []error
	for _, resource := range migratedResources {
		if err := m.migrateStored(ctx, resource+"."+kapv1beta1.GroupVersion.Group); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", resource, err))
		}
	}
	for _, gvk := range ownedKinds {
		if err := m.migrateOwners(ctx, gvk); err != nil {
			errs = append(errs, fmt.Errorf("owners of %s: %w", gvk.Kind, err))
		}
	}
	return errors.Join(errs...)
}

func (m *StorageMigrator) migrateStored(ctx context.Context, name string) error {
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	if err := m.Client.Get(ctx, client.ObjectKey{Name: name}, crd); err != nil {
		return err
	}
	storage, err := storageVersion(crd)
	if err != nil {
		return err
	}
	stored, _, err := unstructured.NestedStringSlice(crd.Object, "status", "storedVersions")
	if err != nil {
		return err
	}
	if slices.Equal(stored, []string{storage}) {
		return nil
	}

	kind, _, err := unstructured.NestedString(crd.Object, "spec", "names", "kind")
	if err != nil {
		return err
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(kapv1beta1.GroupVersion.WithKind(kind + "List"))
	written := 0
	err = m.eachPage(ctx, list, func() error {
		for i := range list.Items {
			// An object that has changed or is gone in the meantime is not left in the
			// earlier version either.
			err := m.Client.Status().Update(ctx, &list.Items[i], client.FieldOwner(FieldOwner))
			switch {
			case apierrors.IsConflict(err) || apierrors.IsNotFound(err):
			case err != nil:
				return fmt.Errorf("writing %s/%s: %w", list.Items[i].GetNamespace(), list.Items[i].GetName(), err)
			default:
				written++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// This fails if the definition has changed since it was read, and with it the version
	// in which the objects were written.
	if err := unstructured.SetNestedStringSlice(crd.Object, []string{storage}, "status", "storedVersions"); err != nil {
		return err
	}
	if err := m.Client.Status().Update(ctx, crd); err != nil {
		return err
	}
	ctrl.LoggerFrom(ctx).Info("migrated the stored resources", "resource", name, "version", storage, "objects", written)
	return nil
}

// storageVersion returns the version in which the API server stores new objects.
func storageVersion(crd *unstructured.Unstructured) (string, error) {
	versions, _, err := unstructured.NestedSlice(crd.Object, "spec", "versions")
	if err != nil {
		return "", err
	}
	for _, v := range versions {
		if v, ok := v.(map[string]any); ok && v["storage"] == true {
			if name, ok := v["name"].(string); ok {
				return name, nil
			}
		}
	}
	return "", errors.New("the definition has no storage version")
}

func (m *StorageMigrator) migrateOwners(ctx context.Context, gvk schema.GroupVersionKind) error {
	list := &metav1.PartialObjectMetadataList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	updated := 0
	err := m.eachPage(ctx, list, func() error {
		for i := range list.Items {
			obj := &list.Items[i]
			before := obj.DeepCopy()
			if !updateOwnerVersions(obj.OwnerReferences) {
				continue
			}
			patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
			if err := client.IgnoreNotFound(m.Client.Patch(ctx, obj, patch, client.FieldOwner(FieldOwner))); err != nil {
				return fmt.Errorf("changing %s/%s: %w", before.Namespace, before.Name, err)
			}
			updated++
		}
		return nil
	}, client.HasLabels{kapv1beta1.LabelAgent})
	if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
		// The kind is optional and not installed.
		return nil
	}
	if updated > 0 {
		ctrl.LoggerFrom(ctx).Info("migrated the owners of objects", "kind", gvk.Kind, "objects", updated)
	}
	return err
}

// updateOwnerVersions changes the references to owners of kap.dev to the current version,
// and reports whether there were any in another one.
func updateOwnerVersions(refs []metav1.OwnerReference) bool {
	changed := false
	for i := range refs {
		gv, err := schema.ParseGroupVersion(refs[i].APIVersion)
		if err == nil && gv.Group == kapv1beta1.GroupVersion.Group && gv != kapv1beta1.GroupVersion {
			refs[i].APIVersion = kapv1beta1.GroupVersion.String()
			changed = true
		}
	}
	return changed
}

// eachPage reads a list in pages and calls visit after each one.
func (m *StorageMigrator) eachPage(ctx context.Context, list client.ObjectList, visit func() error, opts ...client.ListOption) error {
	next := ""
	for {
		page := append([]client.ListOption{client.Limit(migrationPageSize), client.Continue(next)}, opts...)
		if err := m.Client.List(ctx, list, page...); err != nil {
			return err
		}
		next = list.GetContinue()
		if err := visit(); err != nil {
			return err
		}
		if next == "" {
			return nil
		}
	}
}
