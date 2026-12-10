package flow

import (
	"reflect"
	"testing"

	"github.com/leeclarkuk/Bonded/internal/region"
)

var (
	london = region.Location{Region: "aws/eu-west-2", Country: "GB"}
	dublin = region.Location{Region: "aws/eu-west-1", Country: "IE"}
	us     = region.Location{Country: "US"}
)

func inGB(l region.Location) bool { return l.Country == "GB" }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestWalk(t *testing.T) {
	g := New()
	g.Add(Node{ID: "app", Loc: london})
	g.Add(Node{ID: "bucket", Loc: london})
	g.Add(Node{ID: "replica", Loc: dublin})
	g.Add(Node{ID: "apm", Loc: us})
	g.Add(Node{ID: "mystery", Unresolved: "no idea"})
	g.Add(Node{ID: "beyond", Loc: us})
	must(t, g.Link("app", "bucket", Embedding|Document, "snapshots"))
	must(t, g.Link("bucket", "replica", All, "replication"))
	must(t, g.Link("replica", "beyond", All, "")) // past an exit: not followed
	must(t, g.Link("app", "apm", Telemetry, "exporter"))
	must(t, g.Link("app", "mystery", Prompt, ""))

	exits := g.Walk([]string{"app"}, All, inGB)
	got := map[string]Exit{}
	for _, e := range exits {
		got[e.Node.ID] = e
	}
	if len(got) != 3 {
		t.Fatalf("exits = %v, want replica, apm and mystery", exits)
	}
	if r := got["replica"]; r.Data != Embedding|Document || !reflect.DeepEqual(r.Path, []string{"app", "[snapshots] bucket", "[replication] replica"}) {
		t.Errorf("replica: data %v, path %v", r.Data, r.Path)
	}
	if got["apm"].Data != Telemetry {
		t.Errorf("apm should get telemetry only, got %v", got["apm"].Data)
	}
	if got["mystery"].Node.Unresolved == "" {
		t.Error("mystery should be unresolved")
	}
}

// Two paths carrying different classes to the same exit: the exit gets
// both, and the walk doesn't loop on a cycle.
func TestWalkMergesAndStopsOnCycles(t *testing.T) {
	g := New()
	for _, id := range []string{"a", "b", "c"} {
		g.Add(Node{ID: id, Loc: london})
	}
	g.Add(Node{ID: "out", Loc: us})
	must(t, g.Link("a", "b", Prompt, ""))
	must(t, g.Link("a", "c", Document, ""))
	must(t, g.Link("b", "a", All, "")) // cycle
	must(t, g.Link("b", "out", All, ""))
	must(t, g.Link("c", "out", All, ""))
	exits := g.Walk([]string{"a"}, All, inGB)
	if len(exits) != 1 || exits[0].Data != Prompt|Document {
		t.Fatalf("exits = %+v", exits)
	}
}

func TestAddPrefersPlaced(t *testing.T) {
	g := New()
	g.Add(Node{ID: "h", Unresolved: "unknown"})
	g.Add(Node{ID: "h", Loc: london})
	g.Add(Node{ID: "h", Loc: us})
	if n, _ := g.Node("h"); n.Loc != london {
		t.Fatalf("node = %+v", n)
	}
	if err := g.Link("h", "nowhere", All, ""); err == nil {
		t.Error("a flow to an unknown node should fail")
	}
}

func TestParseData(t *testing.T) {
	if d, err := ParseData(nil); err != nil || d != All {
		t.Errorf("empty = %v, %v", d, err)
	}
	if d, err := ParseData([]string{"telemetry", "prompt"}); err != nil || d != Telemetry|Prompt || d.String() != "prompt, telemetry" {
		t.Errorf("got %v, %v", d, err)
	}
	if _, err := ParseData([]string{"secrets"}); err == nil {
		t.Error("unknown class should fail")
	}
}
