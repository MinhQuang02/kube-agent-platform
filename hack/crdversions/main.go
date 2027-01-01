// Command crdversions adds the earlier version of the API to the generated
// CustomResourceDefinitions. Both versions have the same schema, so that objects need
// no conversion, and only the types of the current version are maintained.
//
//	crdversions DIRECTORY
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"
)

const (
	current = "v1beta1"
	earlier = "v1alpha1"
	// stored is the version in which the API server stores objects. Releases before
	// v0.10 serve only the earlier version, and can be restored as long as no object is
	// stored in the current one.
	stored = earlier
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: crdversions DIRECTORY")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "crdversions:", err)
		os.Exit(1)
	}
}

func run(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if data, err = addEarlierVersion(data); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if err := os.WriteFile(f, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// addEarlierVersion returns a CustomResourceDefinition of the current version with the
// earlier version.
func addEarlierVersion(data []byte) ([]byte, error) {
	var crd map[string]any
	if err := yaml.Unmarshal(data, &crd); err != nil {
		return nil, err
	}
	spec, _ := crd["spec"].(map[string]any)
	versions, _ := spec["versions"].([]any)
	if len(versions) != 1 {
		return nil, fmt.Errorf("%d versions, want only the generated one", len(versions))
	}
	generated, _ := versions[0].(map[string]any)
	if generated["name"] != current {
		return nil, fmt.Errorf("the generated version is %v, want %s", generated["name"], current)
	}
	names, _ := spec["names"].(map[string]any)
	deprecated := map[string]any{}
	for k, v := range generated {
		deprecated[k] = v
	}
	deprecated["name"] = earlier
	deprecated["deprecated"] = true
	deprecated["deprecationWarning"] = fmt.Sprintf("%[1]s/%[2]s %[3]s is deprecated; use %[1]s/%[4]s %[3]s", spec["group"], earlier, names["kind"], current)
	for _, v := range []map[string]any{generated, deprecated} {
		v["storage"] = v["name"] == stored
	}
	spec["versions"] = []any{deprecated, generated}
	out, err := yaml.Marshal(crd)
	if err != nil {
		return nil, err
	}
	return bytes.Join([][]byte{[]byte("---\n"), out}, nil), nil
}
