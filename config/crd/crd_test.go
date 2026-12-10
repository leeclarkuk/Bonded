package crd

import (
	"os"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
)

// The CRD is hand-written; keep it in step with the Go types.
func TestCRD(t *testing.T) {
	raw, err := os.ReadFile("bonded.dev_databoundaries.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	dig := func(m any, keys ...string) any {
		for _, k := range keys {
			mm, ok := m.(map[string]any)
			if !ok {
				return nil
			}
			m = mm[k]
		}
		return m
	}
	if dig(doc, "spec", "group") != v1alpha1.Group || dig(doc, "spec", "names", "kind") != v1alpha1.KindDataBoundary {
		t.Fatalf("unexpected group or kind: %v %v", dig(doc, "spec", "group"), dig(doc, "spec", "names", "kind"))
	}
	versions, _ := dig(doc, "spec", "versions").([]any)
	if len(versions) != 1 || dig(versions[0], "name") != v1alpha1.Version {
		t.Fatal("want one version, " + v1alpha1.Version)
	}
	spec := dig(versions[0], "schema", "openAPIV3Schema", "properties", "spec", "properties")
	for _, f := range []string{"description", "regions", "cluster", "scope", "endpoints", "exceptions", "requireEgressPolicy"} {
		if dig(spec, f, "type") == nil {
			t.Errorf("spec.%s has no schema", f)
		}
	}
	data, _ := dig(spec, "exceptions", "items", "properties", "data", "items", "enum").([]any)
	want := map[any]bool{v1alpha1.DataPrompt: true, v1alpha1.DataEmbedding: true, v1alpha1.DataDocument: true, v1alpha1.DataTelemetry: true}
	if len(data) != len(want) {
		t.Fatalf("exception data enum = %v", data)
	}
	for _, d := range data {
		if !want[d] {
			t.Errorf("unexpected data class %v in the enum", d)
		}
	}
}
