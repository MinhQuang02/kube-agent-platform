package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kapv1beta1 "github.com/MinhQuang02/kube-agent-platform/api/v1beta1"
)

// Resources that an earlier release stored are moved to the version in which the
// definitions store them now, which allows the earlier version to be removed later.
func TestStorageMigration(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	storeIn(t, "v1alpha1")
	t.Cleanup(func() { storeIn(t, "v1beta1") })

	ns := newNamespace(t)
	agent := createAgent(t, ns, func(a *kapv1beta1.Agent) {
		a.Spec.Mode = kapv1beta1.AgentModeTask
		a.Spec.Replicas = nil
	})
	task := &kapv1beta1.AgentTask{
		ObjectMeta: metav1.ObjectMeta{Name: "once", Namespace: ns},
		Spec:       kapv1beta1.AgentTaskSpec{Agent: agent.Name},
	}
	if err := k8sClient.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	job := &batchv1.Job{}
	eventually(t, "the job of the task, owned in the earlier version", func() error {
		if err := get(t, ns, task.Name, task); err != nil {
			return err
		}
		if task.Status.JobName == "" {
			return errors.New("no job")
		}
		if err := get(t, ns, task.Status.JobName, job); err != nil {
			return err
		}
		job.OwnerReferences[0].APIVersion = earlierVersion
		return k8sClient.Update(ctx, job)
	})
	policy := denyShell(ns, "guard")
	if err := k8sClient.Create(ctx, policy); err != nil {
		t.Fatal(err)
	}
	objects := map[string]client.Object{"agents": agent, "agenttasks": task, "agentpolicies": policy}
	for resource, obj := range objects {
		if got := versionInEtcd(t, resource, obj); got != "v1alpha1" {
			t.Fatalf("%s is stored in %s, want the version of the earlier release", resource, got)
		}
	}

	// The definitions of this release are installed.
	storeIn(t, "v1beta1")
	if got := storedVersions(t, "agents"); len(got) != 2 {
		t.Fatalf("stored versions = %v, want both before the migration", got)
	}
	for _, obj := range objects {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			t.Fatal(err)
		}
	}
	generation, fields := policy.Generation, policy.ManagedFields

	migrator := &StorageMigrator{Client: k8sClient}
	if err := migrator.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for resource, obj := range objects {
		if got := versionInEtcd(t, resource, obj); got != "v1beta1" {
			t.Errorf("%s is stored in %s after the migration", resource, got)
		}
	}
	for _, resource := range migratedResources {
		if got := storedVersions(t, resource); !slices.Equal(got, []string{"v1beta1"}) {
			t.Errorf("stored versions of %s = %v, want only v1beta1", resource, got)
		}
	}
	if err := get(t, ns, policy.Name, policy); err != nil {
		t.Fatal(err)
	}
	if policy.Generation != generation {
		t.Errorf("generation = %d, want the unchanged %d", policy.Generation, generation)
	}
	if len(policy.ManagedFields) != len(fields) {
		t.Errorf("the migration took ownership of fields: %+v", policy.ManagedFields)
	}
	if err := get(t, ns, job.Name, job); err != nil {
		t.Fatal(err)
	}
	if err := ownedBy(job, task); err != nil {
		t.Errorf("job: %v", err)
	}

	// Nothing is written once the migration is complete.
	version := policy.ResourceVersion
	if err := migrator.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := get(t, ns, policy.Name, policy); err != nil {
		t.Fatal(err)
	}
	if policy.ResourceVersion != version {
		t.Error("the second migration wrote the policy again")
	}
}

// The definition keeps the earlier version until every object has been moved.
func TestStorageMigrationFailure(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	storeIn(t, "v1alpha1")
	t.Cleanup(func() { storeIn(t, "v1beta1") })
	ns := newNamespace(t)
	for _, name := range []string{"one", "two"} {
		if err := k8sClient.Create(ctx, denyShell(ns, name)); err != nil {
			t.Fatal(err)
		}
	}
	storeIn(t, "v1beta1")

	watching, err := client.NewWithWatch(restConfig, client.Options{Scheme: k8sClient.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	failing := interceptor.NewClient(watching, interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if obj.GetNamespace() == ns && obj.GetName() == "two" {
				return errors.New("etcd is full")
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	err = (&StorageMigrator{Client: failing}).Migrate(ctx)
	if err == nil || !strings.Contains(err.Error(), "agentpolicies: writing "+ns+"/two: etcd is full") {
		t.Fatalf("error = %v, want the object that could not be written", err)
	}
	if got := storedVersions(t, "agentpolicies"); !slices.Contains(got, "v1alpha1") {
		t.Errorf("stored versions = %v, want v1alpha1 to be kept", got)
	}
	if got := storedVersions(t, "toolservers"); !slices.Equal(got, []string{"v1beta1"}) {
		t.Errorf("stored versions of another resource = %v, want it to be migrated", got)
	}
	if err := (&StorageMigrator{Client: k8sClient}).Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := storedVersions(t, "agentpolicies"); !slices.Equal(got, []string{"v1beta1"}) {
		t.Errorf("stored versions = %v after the retry, want only v1beta1", got)
	}
}

// storeIn changes the version in which the definitions store objects, and waits until the
// API server does.
func storeIn(t *testing.T, version string) {
	t.Helper()
	ctx := context.Background()
	for _, resource := range migratedResources {
		eventually(t, resource+" to be stored in "+version, func() error {
			crd := definition(t, resource)
			versions, _, err := unstructured.NestedSlice(crd.Object, "spec", "versions")
			if err != nil {
				return err
			}
			for _, v := range versions {
				v := v.(map[string]any)
				v["storage"] = v["name"] == version
			}
			if err := unstructured.SetNestedSlice(crd.Object, versions, "spec", "versions"); err != nil {
				return err
			}
			return k8sClient.Update(ctx, crd)
		})
	}
	ns, n := newNamespace(t), 0
	eventually(t, "the API server to store objects in "+version, func() error {
		n++
		probe := denyShell(ns, fmt.Sprintf("probe-%d", n))
		if err := k8sClient.Create(ctx, probe); err != nil {
			return err
		}
		if got := versionInEtcd(t, "agentpolicies", probe); got != version {
			return fmt.Errorf("stored in %s", got)
		}
		return nil
	})
}

func denyShell(namespace, name string) *kapv1beta1.AgentPolicy {
	return &kapv1beta1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: kapv1beta1.AgentPolicySpec{Rules: []kapv1beta1.PolicyRule{{
			Name: "no-shell", Action: kapv1beta1.RuleActionDeny, Match: kapv1beta1.RuleMatch{Tools: []string{"*/shell"}},
		}}},
	}
}

func definition(t *testing.T, resource string) *unstructured.Unstructured {
	t.Helper()
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: resource + ".kap.dev"}, crd); err != nil {
		t.Fatal(err)
	}
	return crd
}

func storedVersions(t *testing.T, resource string) []string {
	t.Helper()
	versions, _, err := unstructured.NestedStringSlice(definition(t, resource).Object, "status", "storedVersions")
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

// versionInEtcd returns the version in which an object is stored.
func versionInEtcd(t *testing.T, resource string, obj client.Object) string {
	t.Helper()
	key := path.Join("/registry/kap.dev", resource, obj.GetNamespace(), obj.GetName())
	body, err := json.Marshal(map[string]string{"key": base64.StdEncoding.EncodeToString([]byte(key))})
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Post(etcdURL+"/v3/kv/range", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var found struct {
		KVs []struct {
			Value []byte `json:"value"`
		} `json:"kvs"`
	}
	if err := json.Unmarshal(data, &found); err != nil || len(found.KVs) != 1 {
		t.Fatalf("reading %s: %v: %s", key, err, data)
	}
	var stored metav1.TypeMeta
	if err := json.Unmarshal(found.KVs[0].Value, &stored); err != nil {
		t.Fatal(err)
	}
	return stored.GroupVersionKind().Version
}
