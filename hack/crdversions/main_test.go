package main

import (
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const generated = `---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  names:
    kind: Widget
  versions:
  - name: v1beta1
    schema:
      openAPIV3Schema:
        description: Widget is a thing.
        type: object
    served: true
    storage: true
    subresources:
      status: {}
`

func TestAddEarlierVersion(t *testing.T) {
	out, err := addEarlierVersion([]byte(generated))
	if err != nil {
		t.Fatal(err)
	}
	var crd struct {
		Spec struct {
			Versions []map[string]any `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(out, &crd); err != nil {
		t.Fatal(err)
	}
	if len(crd.Spec.Versions) != 2 {
		t.Fatalf("versions = %v, want two", crd.Spec.Versions)
	}
	old, cur := crd.Spec.Versions[0], crd.Spec.Versions[1]
	if old["name"] != "v1alpha1" || cur["name"] != "v1beta1" {
		t.Errorf("versions are %v and %v, want v1alpha1 and v1beta1", old["name"], cur["name"])
	}
	if old["storage"] != false || cur["storage"] != true {
		t.Errorf("storage is %v and %v, want the current version to be stored", old["storage"], cur["storage"])
	}
	if old["served"] != true || cur["served"] != true {
		t.Error("both versions must be served")
	}
	if want := "example.com/v1alpha1 Widget is deprecated; use example.com/v1beta1 Widget"; old["deprecated"] != true || old["deprecationWarning"] != want {
		t.Errorf("deprecation = %v, %v, want %q", old["deprecated"], old["deprecationWarning"], want)
	}
	if cur["deprecated"] != nil {
		t.Error("the current version is deprecated")
	}
	for _, k := range []string{"schema", "subresources"} {
		if old[k] == nil || !reflect.DeepEqual(old[k], cur[k]) {
			t.Errorf("%s differs between the versions: %v and %v", k, old[k], cur[k])
		}
	}
}

// The generator must not run on its own output, or on another version than the one
// whose types are maintained.
func TestAddEarlierVersionRejectsOtherInput(t *testing.T) {
	both, err := addEarlierVersion([]byte(generated))
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]string{
		"both versions":   string(both),
		"another version": strings.Replace(generated, "name: v1beta1", "name: v1", 1),
		"no versions":     "spec: {}",
	} {
		if _, err := addEarlierVersion([]byte(in)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
