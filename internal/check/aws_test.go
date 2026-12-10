package check

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/load"
)

func TestStorage(t *testing.T) {
	rep := runOn(t, "../../testdata/storage")
	b := rep.Boundaries[0]
	type row struct{ kind, to, where string }
	var got []row
	for _, f := range b.Findings {
		got = append(got, row{f.Kind, f.To, f.Where})
	}
	want := []row{
		{v1alpha1.FindingEgress, "Bucket/vectors-dr", "aws/us-east-1 (US)"},
		{v1alpha1.FindingEgress, "DBInstanceAutomatedBackupsReplication/rag-pg-backups", "aws/us-east-2 (US)"},
		{v1alpha1.FindingEgress, "Instance/rag-pg-replica", "aws/eu-west-1 (IE)"},
		{v1alpha1.FindingUnresolved, "s3://partner-drop", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %+v\nwant %+v", got, want)
	}
	if p := b.Findings[0].Path; !reflect.DeepEqual(p, []string{
		"StatefulSet/rag/qdrant",
		"[ConfigMap qdrant/production.yaml] Bucket/vectors-backup",
		"[replication BucketReplicationConfiguration/vectors-backup-dr] Bucket/vectors-dr",
	}) {
		t.Errorf("bucket path = %v", p)
	}
	if p := b.Findings[2].Path; !reflect.DeepEqual(p, []string{
		"Deployment/rag/chat", "[secret pg-conn] Instance/rag-pg", "[read replica] Instance/rag-pg-replica",
	}) {
		t.Errorf("replica path = %v", p)
	}
	if b.Findings[0].Summary != "all data reach Bucket/vectors-dr in aws/us-east-1 (US)" {
		t.Errorf("summary = %q", b.Findings[0].Summary)
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

// fixture writes a manifest next to a boundary over namespace app.
func fixture(t *testing.T, body string) *Report {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.yaml")
	head := `apiVersion: bonded.dev/v1alpha1
kind: DataBoundary
metadata: {name: b, namespace: app}
spec: {regions: [GB], cluster: {region: aws/eu-west-2}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: app, namespace: app}
spec:
  template:
    spec:
      containers: [{name: app, image: app, env: [{name: BUCKET, value: src-bucket}]}]
---
`
	if err := os.WriteFile(p, []byte(head+body), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := load.Files([]string{p}, "default")
	if err != nil {
		t.Fatal(err)
	}
	return pathsOnly(Run(in))
}

func tos(r *Report) []string {
	var out []string
	for _, f := range r.Boundaries[0].Findings {
		out = append(out, f.Kind+" "+f.To)
	}
	return out
}

// Before v1beta2 a rule's destination is a list, and a destination can be
// named by ARN.
func TestReplicationV1beta1(t *testing.T) {
	rep := fixture(t, `apiVersion: s3.aws.upbound.io/v1beta1
kind: Bucket
metadata: {name: src, annotations: {crossplane.io/external-name: src-bucket}}
spec: {forProvider: {region: eu-west-2}}
---
apiVersion: s3.aws.upbound.io/v1beta1
kind: Bucket
metadata: {name: dst}
spec: {forProvider: {region: eu-central-1}}
---
apiVersion: s3.aws.upbound.io/v1beta1
kind: BucketReplicationConfiguration
metadata: {name: r}
spec:
  forProvider:
    region: eu-west-2
    bucket: src-bucket
    rule: [{status: Enabled, destination: [{bucket: "arn:aws:s3:::dst"}]}]
`)
	if got := tos(rep); !reflect.DeepEqual(got, []string{"Egress Bucket/dst"}) {
		t.Fatalf("findings = %v", got)
	}
}

// Namespaced (.m.) resources resolve refs in their own namespace, and a
// replication destination missing from the manifests fails closed.
func TestReplicationNamespaced(t *testing.T) {
	rep := fixture(t, `apiVersion: s3.aws.m.upbound.io/v1beta1
kind: Bucket
metadata: {name: src, namespace: app, annotations: {crossplane.io/external-name: src-bucket}}
spec: {forProvider: {region: eu-west-2}}
---
apiVersion: s3.aws.m.upbound.io/v1beta1
kind: BucketReplicationConfiguration
metadata: {name: r, namespace: app}
spec:
  forProvider:
    region: eu-west-2
    bucketRef: {name: src}
    rule: [{status: Enabled, destination: {bucket: "arn:aws:s3:::somewhere-else"}}]
`)
	if got := tos(rep); !reflect.DeepEqual(got, []string{"Unresolved s3://somewhere-else"}) {
		t.Fatalf("findings = %v", got)
	}
}

func TestBucketWithoutRegionFailsClosed(t *testing.T) {
	rep := fixture(t, `apiVersion: s3.aws.upbound.io/v1beta2
kind: Bucket
metadata: {name: src-bucket}
spec: {forProvider: {}}
`)
	if got := tos(rep); !reflect.DeepEqual(got, []string{"Unresolved Bucket/src-bucket"}) {
		t.Fatalf("findings = %v", got)
	}
}

// A workload that doesn't name a bucket isn't linked to it, and a bucket
// replicated from outside the manifests is a warning, not a path.
func TestUnreferenced(t *testing.T) {
	rep := fixture(t, `apiVersion: s3.aws.upbound.io/v1beta2
kind: Bucket
metadata: {name: other}
spec: {forProvider: {region: us-east-1}}
---
apiVersion: s3.aws.upbound.io/v1beta2
kind: BucketReplicationConfiguration
metadata: {name: r}
spec:
  forProvider: {region: eu-west-2, bucket: not-here, rule: [{status: Enabled, destination: {bucketRef: {name: other}}}]}
`)
	if got := tos(rep); len(got) != 0 {
		t.Fatalf("findings = %v", got)
	}
	if len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], `"not-here"`) {
		t.Fatalf("warnings = %v", rep.Warnings)
	}
}
