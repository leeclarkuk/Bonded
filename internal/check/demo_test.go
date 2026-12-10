package check

import (
	"reflect"
	"testing"
)

// The demo: two stacks that differ in three files. rag-london stays in
// the UK; rag-leaky leaves it three ways.
func TestDemo(t *testing.T) {
	rep := runOn(t, "../../examples/demo")
	if len(rep.Boundaries) != 2 || len(rep.Warnings) != 0 {
		t.Fatalf("boundaries = %d, warnings = %v", len(rep.Boundaries), rep.Warnings)
	}
	leaky, london := rep.Boundaries[0], rep.Boundaries[1]
	if !london.Inside || london.Boundary != "DataBoundary/rag-london/uk-only" || len(london.Findings) != 0 {
		t.Errorf("rag-london = %+v", london)
	}
	var got []string
	for _, f := range leaky.Findings {
		got = append(got, f.Kind+" "+f.To+" "+f.Where)
	}
	want := []string{
		"Egress Bucket/leaky-vectors-dr aws/us-east-1 (US)",
		"Egress Cluster/msk-dublin aws/eu-west-1 (IE)",
		"Egress api.honeycomb.io US",
	}
	if leaky.Inside || !reflect.DeepEqual(got, want) {
		t.Fatalf("rag-leaky findings = %v\nwant %v", got, want)
	}
}
