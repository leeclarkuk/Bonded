package check

import (
	"reflect"
	"strings"
	"testing"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/region"
)

var locUS = region.Location{Country: "US"}

// sends is a source for tests only. It reads flows from an annotation,
// "url=class,class url=class", on each workload.
func sends(s *Stack) {
	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		md, _ := o.Raw["metadata"].(map[string]any)
		ann, _ := md["annotations"].(map[string]any)
		spec, _ := ann["test.bonded.dev/sends"].(string)
		for _, f := range strings.Fields(spec) {
			url, classes, _ := strings.Cut(f, "=")
			d, err := flow.ParseData(strings.Split(classes, ","))
			if err != nil {
				panic(err)
			}
			if err := s.Graph.Link(ID(o, s.NS(o)), s.Host(url), d, "test"); err != nil {
				panic(err)
			}
		}
	}
}

func runOn(t *testing.T, paths ...string) *Report {
	t.Helper()
	old := sources
	sources = append(append([]Source{}, sources...), sends)
	t.Cleanup(func() { sources = old })
	in, err := load.Files(paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	return pathsOnly(Run(in))
}

func TestStack(t *testing.T) {
	rep := runOn(t, "../../testdata/stack")
	if !rep.Failed() || len(rep.Boundaries) != 1 {
		t.Fatalf("want one failing boundary, got %+v", rep)
	}
	b := rep.Boundaries[0]
	if b.Boundary != "DataBoundary/rag/uk-only" || b.Regions != "GB" || b.Workloads != 3 {
		t.Errorf("result header = %+v", b)
	}
	type row struct{ kind, to, where string }
	var got []row
	for _, f := range b.Findings {
		got = append(got, row{f.Kind, f.To, f.Where})
	}
	want := []row{
		{v1alpha1.FindingEgress, "api.openai.com", "US"},
		{v1alpha1.FindingUnresolved, "mystery.example.net", ""},
		{v1alpha1.FindingExcepted, "api.eu1.honeycomb.io", "EU"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %+v\nwant %+v", got, want)
	}
	egress := b.Findings[0]
	if !reflect.DeepEqual(egress.Data, []string{"prompt", "embedding"}) ||
		egress.Summary != "prompts, embeddings reach api.openai.com in US" ||
		!reflect.DeepEqual(egress.Path, []string{"StatefulSet/rag/qdrant", "[test] api.openai.com"}) {
		t.Errorf("egress = %+v", egress)
	}
	if b.Findings[2].Reason == "" {
		t.Error("an excepted finding should carry its reason")
	}
}

// Workloads outside the scope are not starting points, even when they
// send data out.
func TestScope(t *testing.T) {
	rep := runOn(t, "../../testdata/stack")
	for _, f := range rep.Boundaries[0].Findings {
		if f.To == "api.anthropic.com" {
			t.Fatalf("a workload outside the scope was followed: %+v", f)
		}
	}
}

// An exception for one class leaves the others failing.
func TestExceptionSplitsData(t *testing.T) {
	b := v1alpha1.DataBoundary{Spec: v1alpha1.DataBoundarySpec{
		Exceptions: []v1alpha1.Exception{{To: "*.honeycomb.io", Data: []string{"telemetry"}, Reason: "ok"}},
	}}
	g := flow.New()
	g.Add(flow.Node{ID: "api.honeycomb.io", Loc: locUS})
	n, _ := g.Node("api.honeycomb.io")
	out := findings(b, flow.Exit{Node: n, Data: flow.Prompt | flow.Telemetry, Path: []string{"x"}})
	if len(out) != 2 || out[0].Kind != v1alpha1.FindingExcepted || out[1].Kind != v1alpha1.FindingEgress ||
		!reflect.DeepEqual(out[1].Data, []string{"prompt"}) {
		t.Fatalf("findings = %+v", out)
	}
}

func TestEmptyScopeFailsClosed(t *testing.T) {
	in := &load.Input{DefaultNamespace: "default", Namespaces: map[string]bool{}}
	in.Boundaries = []v1alpha1.DataBoundary{{
		Metadata: v1alpha1.ObjectMeta{Name: "b", Namespace: "empty"},
		Spec: v1alpha1.DataBoundarySpec{
			Regions: []string{"GB"}, Cluster: v1alpha1.Cluster{Region: "aws/eu-west-2"},
			Scope: v1alpha1.Scope{Namespaces: []string{"empty"}},
		},
	}}
	rep := pathsOnly(Run(in))
	if !rep.Failed() || rep.Boundaries[0].Findings[0].Kind != v1alpha1.FindingUnresolved {
		t.Fatalf("an empty scope should fail closed: %+v", rep)
	}
}

// A cluster outside the boundary puts every workload outside it.
func TestClusterOutside(t *testing.T) {
	in, err := load.Files([]string{"../../testdata/stack"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	in.Boundaries[0].Spec.Cluster.Region = "aws/us-east-1"
	rep := pathsOnly(Run(in))
	if !rep.Failed() || len(rep.Boundaries[0].Findings) != 3 {
		t.Fatalf("want each of the 3 workloads reported, got %+v", rep.Boundaries[0].Findings)
	}
	for _, f := range rep.Boundaries[0].Findings {
		if f.Kind != v1alpha1.FindingEgress || len(f.Path) != 1 {
			t.Errorf("finding = %+v", f)
		}
	}
}

// pathsOnly drops OpenEgress findings, so tests about paths needn't add an
// egress policy to every fixture. The egress tests keep them.
func pathsOnly(r *Report) *Report {
	for i, b := range r.Boundaries {
		var keep []v1alpha1.Finding
		for _, f := range b.Findings {
			if f.Kind != v1alpha1.FindingOpenEgress {
				keep = append(keep, f)
			}
		}
		r.Boundaries[i].Findings = keep
	}
	return r
}
