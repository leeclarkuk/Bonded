package load

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFiles(t *testing.T) {
	in, err := Files([]string{"../../testdata/stack"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Boundaries) != 1 || in.Boundaries[0].Spec.Scope.Namespaces[0] != "rag" {
		t.Fatalf("boundaries = %+v", in.Boundaries)
	}
	// The List is unpacked; the Namespace is kept as an object too.
	if got := len(in.ByKind("apps", "Deployment")); got != 2 {
		t.Errorf("Deployments = %d, want 2", got)
	}
	if len(in.ByKind("batch", "CronJob")) != 1 || len(in.ByKind("", "Namespace")) != 1 {
		t.Error("CronJob or Namespace missing")
	}
	for _, ns := range []string{"rag", "other"} {
		if !in.Namespaces[ns] {
			t.Errorf("namespace %s not recorded", ns)
		}
	}
}

func TestStrict(t *testing.T) {
	_, err := Files([]string{"../../testdata/bad/unknown-field.yaml"}, "default")
	if err == nil || !strings.Contains(err.Error(), "regoins") {
		t.Fatalf("an unknown field should fail, got %v", err)
	}
}

func TestDefaults(t *testing.T) {
	in, err := Files([]string{write(t, `
apiVersion: bonded.dev/v1alpha1
kind: DataBoundary
metadata: {name: b}
spec: {regions: [GB], cluster: {region: aws/eu-west-2}}
`)}, "team")
	if err != nil {
		t.Fatal(err)
	}
	b := in.Boundaries[0]
	if b.Metadata.Namespace != "team" || len(b.Spec.Scope.Namespaces) != 1 || b.Spec.Scope.Namespaces[0] != "team" {
		t.Fatalf("defaults not applied: %+v", b)
	}
}

func TestValidate(t *testing.T) {
	for name, c := range map[string]struct{ spec, want string }{
		"bad region":       {`{regions: [London], cluster: {region: aws/eu-west-2}}`, "spec.regions"},
		"no regions":       {`{regions: [], cluster: {region: aws/eu-west-2}}`, "spec.regions"},
		"country cluster":  {`{regions: [GB], cluster: {region: GB}}`, "spec.cluster.region"},
		"no cluster":       {`{regions: [GB]}`, "spec.cluster.region"},
		"endpoint region":  {`{regions: [GB], cluster: {region: aws/eu-west-2}, endpoints: [{host: x, region: mars}]}`, "spec.endpoints[0].region"},
		"exception reason": {`{regions: [GB], cluster: {region: aws/eu-west-2}, exceptions: [{to: x}]}`, "reason is empty"},
		"exception data":   {`{regions: [GB], cluster: {region: aws/eu-west-2}, exceptions: [{to: x, data: [pii], reason: r}]}`, "unknown data class"},
	} {
		_, err := Files([]string{write(t, "apiVersion: bonded.dev/v1alpha1\nkind: DataBoundary\nmetadata: {name: b}\nspec: "+c.spec+"\n")}, "default")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, c.want)
		}
	}
}

func TestUnknownKindWarns(t *testing.T) {
	in, err := Files([]string{write(t, "apiVersion: bonded.dev/v1alpha1\nkind: Boundary\nmetadata: {name: b}\n---\n{}\n---\nkind: Thing\n")}, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Warnings) != 3 { // the unknown kind, {} and the document with no apiVersion
		t.Fatalf("warnings = %v", in.Warnings)
	}
}
