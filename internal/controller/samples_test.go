package controller

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/policy"
)

func loadSamples(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "config", "samples", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var objs []*unstructured.Unstructured
	for _, f := range files {
		if filepath.Base(f) == "kustomization.yaml" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("decoding %s: %v", f, err)
			}
			if len(u.Object) > 0 {
				objs = append(objs, u)
			}
		}
	}
	if len(objs) == 0 {
		t.Fatal("no samples found")
	}
	return objs
}

func TestSamplesAreValid(t *testing.T) {
	requireEnvtest(t)
	ns := newNamespace(t)
	for _, u := range loadSamples(t) {
		u.SetNamespace(ns)
		if err := k8sClient.Create(context.Background(), u, client.DryRunAll); err != nil {
			t.Errorf("sample %s %s is invalid: %v", u.GetKind(), u.GetName(), err)
		}
	}
}

func TestSamplePoliciesCompile(t *testing.T) {
	compiler, err := policy.NewCompiler()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range loadSamples(t) {
		if u.GetKind() != "AgentPolicy" {
			continue
		}
		found = true
		p := &kapv1alpha1.AgentPolicy{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, p); err != nil {
			t.Fatal(err)
		}
		if _, err := compiler.Compile(p); err != nil {
			t.Errorf("sample policy %s does not compile: %v", p.Name, err)
		}
	}
	if !found {
		t.Fatal("no sample AgentPolicy found")
	}
}
