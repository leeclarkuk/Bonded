package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	var out, errb bytes.Buffer
	// With no sources yet that leave the cluster, the stack stays inside.
	if code := run([]string{"check", "-f", "../../testdata/stack"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
	want := "✓ DataBoundary/rag/uk-only keeps its data in GB (3 workload(s) followed, 3 with open egress)\n" +
		"  OpenEgress CronJob/rag/ingest has no egress policy that limits where it sends data\n" +
		"  OpenEgress Deployment/rag/chat has no egress policy that limits where it sends data\n" +
		"  OpenEgress StatefulSet/rag/qdrant has no egress policy that limits where it sends data\n"
	if out.String() != want {
		t.Errorf("got %q\nwant %q", out.String(), want)
	}
}

func TestRunFails(t *testing.T) {
	dir := t.TempDir()
	body := "apiVersion: bonded.dev/v1alpha1\nkind: DataBoundary\nmetadata: {name: b, namespace: empty}\nspec: {regions: [GB], cluster: {region: aws/eu-west-2}}\n"
	if err := os.WriteFile(filepath.Join(dir, "b.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"check", "-f", dir}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "✗ DataBoundary/empty/b") || !strings.Contains(out.String(), "Unresolved") {
		t.Errorf("output:\n%s", out.String())
	}
	out.Reset()
	if code := run([]string{"check", "-f", dir, "-o", "json"}, &out, &errb); code != 2 {
		t.Fatalf("json exit %d", code)
	}
	var rep struct {
		Boundaries []struct{ Inside bool } `json:"boundaries"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Boundaries) != 1 || rep.Boundaries[0].Inside {
		t.Fatalf("json = %s (%v)", out.String(), err)
	}
}

func TestRunErrors(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"scan"},
		{"check"},
		{"check", "-f", "../../testdata/bad"},
		{"check", "-f", "../../testdata/stack", "-o", "xml"},
	} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 1 {
			t.Errorf("%v: exit %d, want 1", args, code)
		}
	}
}

func TestVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 || out.String() != "bonded dev (none, unknown)\n" {
		t.Fatalf("exit %d: %q", code, out.String())
	}
}
