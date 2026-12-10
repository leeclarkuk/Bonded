package check

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/leeclarkuk/Bonded/internal/load"
)

func TestKafka(t *testing.T) {
	rep := runOn(t, "../../testdata/kafka")
	if got := tos(rep); !reflect.DeepEqual(got, []string{
		"Egress Cluster/msk-dublin",
		"Egress arn:aws:kafka:us-east-1:111122223333:cluster/analytics/1b2c3d4e-5f60",
		"Egress s3://acme-archive-us",
	}) {
		t.Fatalf("findings = %v", got)
	}
	f := rep.Boundaries[0].Findings
	if !reflect.DeepEqual(f[0].Path, []string{
		"Deployment/rag/ingest-api",
		"[env KAFKA_BOOTSTRAP_SERVERS] Kafka/rag/rag",
		"[KafkaMirrorMaker2/rag/dr: chunks, documents] Cluster/msk-dublin",
	}) {
		t.Errorf("mirror path = %v", f[0].Path)
	}
	if f[1].Where != "aws/us-east-1 (US)" || !strings.Contains(f[1].Path[2], "(topics events)") {
		t.Errorf("replicator finding = %+v", f[1])
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

// kafkaFixture is a boundary over namespace app, a Strimzi cluster k in it
// and a workload that produces to k.
func kafkaFixture(t *testing.T, body string) *Report {
	t.Helper()
	head := `apiVersion: bonded.dev/v1alpha1
kind: DataBoundary
metadata: {name: b, namespace: app}
spec: {regions: [GB], cluster: {region: aws/eu-west-2}}
---
apiVersion: kafka.strimzi.io/v1
kind: Kafka
metadata: {name: k, namespace: app}
spec: {kafka: {listeners: [{name: plain, port: 9092, type: internal, tls: false}]}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: app, namespace: app}
spec:
  template:
    spec:
      containers: [{name: app, image: app, env: [{name: KAFKA, value: "k-kafka-bootstrap:9092"}]}]
---
`
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte(head+body), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := load.Files([]string{p}, "default")
	if err != nil {
		t.Fatal(err)
	}
	return pathsOnly(Run(in))
}

func TestMirrorTargets(t *testing.T) {
	for _, c := range []struct {
		name, target, source string
		want                 []string
	}{
		{"unknown external host", "kafka.dr.example.com:9093", "k-kafka-bootstrap.app.svc.cluster.local:9092",
			[]string{"Unresolved kafka.dr.example.com"}},
		{"serverless MSK placed by its host", "boot-abc.c1.kafka-serverless.us-east-2.amazonaws.com:9098", "k-kafka-plain-bootstrap.app:9092",
			[]string{"Egress boot-abc.c1.kafka-serverless.us-east-2.amazonaws.com"}},
		{"mirror within the cluster", "k-kafka-bootstrap.app.svc:9092", "k-kafka-brokers:9092", nil},
		{"source cluster nothing in scope reaches", "kafka.dr.example.com:9093", "k-kafka-bootstrap.other:9092", nil},
	} {
		body := "apiVersion: kafka.strimzi.io/v1\nkind: KafkaMirrorMaker2\nmetadata: {name: m, namespace: app}\nspec:\n  replicas: 1\n" +
			"  target: {alias: t, bootstrapServers: \"" + c.target + "\", groupId: g, configStorageTopic: c, statusStorageTopic: s, offsetStorageTopic: o}\n" +
			"  mirrors: [{source: {alias: s, bootstrapServers: \"" + c.source + "\"}}]\n"
		if got := tos(kafkaFixture(t, body)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTopicNote(t *testing.T) {
	s := &Stack{}
	k := &kafkaIndex{topics: map[string][]string{"c": {"documents", "chunks", "audit"}}}
	for _, c := range []struct{ include, exclude, want string }{
		{"", "", ": audit, chunks, documents"},
		{"documents|chunks", "", ": chunks, documents"},
		{".*", "audit", ": chunks, documents"},
		{"nothing", "", ` (topics "nothing")`},
		{"(", "", ` (topics "(")`},
	} {
		if got := s.topicNote(k, "c", c.include, c.exclude); got != c.want {
			t.Errorf("topicNote(%q, %q) = %q, want %q", c.include, c.exclude, got, c.want)
		}
	}
}

func TestSinks(t *testing.T) {
	connect := `apiVersion: kafka.strimzi.io/v1
kind: KafkaConnect
metadata: {name: c, namespace: app}
spec: {replicas: 1, bootstrapServers: "k-kafka-bootstrap:9092", groupId: g, configStorageTopic: c, statusStorageTopic: s, offsetStorageTopic: o}
---
`
	for _, c := range []struct {
		name, connector string
		want            []string
	}{
		{"bucket with no region", "class: x.S3SinkConnector\n    config: {topics: a, s3.bucket.name: lost}", []string{"Unresolved s3://lost"}},
		{"jdbc sink", "class: x.JdbcSinkConnector\n    config: {topics: a, connection.url: \"jdbc:postgresql://db.us-east-1.rds.amazonaws.com:5432/x\"}", []string{"Egress db.us-east-1.rds.amazonaws.com"}},
		{"mirror source connector", "class: org.apache.kafka.connect.mirror.MirrorSourceConnector\n    config: {source.cluster.bootstrap.servers: \"k-kafka-bootstrap:9092\", target.cluster.bootstrap.servers: \"b-1.x.y.c1.kafka.us-west-2.amazonaws.com:9098\"}", []string{"Egress b-1.x.y.c1.kafka.us-west-2.amazonaws.com"}},
		{"source connector", "class: x.HttpSourceConnector\n    config: {http.url: https://api.us.example.com}", nil},
	} {
		body := connect + "apiVersion: kafka.strimzi.io/v1\nkind: KafkaConnector\nmetadata: {name: s, namespace: app, labels: {strimzi.io/cluster: c}}\nspec:\n    " + c.connector + "\n"
		if got := tos(kafkaFixture(t, body)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
	rep := kafkaFixture(t, "apiVersion: kafka.strimzi.io/v1\nkind: KafkaConnector\nmetadata: {name: s, namespace: app, labels: {strimzi.io/cluster: missing}}\nspec: {class: x.S3SinkConnector}\n")
	if len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], "KafkaConnect that isn't in the manifests") {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

func TestARN(t *testing.T) {
	for arn, want := range map[string]string{
		"arn:aws:rds:eu-west-2:1:db:rag-pg":                 "rag-pg",
		"arn:aws:s3:::bucket":                               "bucket",
		"arn:aws:kafka:eu-west-1:1:cluster/msk-dublin/uuid": "msk-dublin",
		"not-an-arn": "not-an-arn",
	} {
		if got := arnName(arn); got != want {
			t.Errorf("arnName(%q) = %q, want %q", arn, got, want)
		}
	}
	if l, ok := arnRegion("arn:aws:kafka:eu-west-1:1:cluster/x/y"); !ok || l.Region != "aws/eu-west-1" {
		t.Errorf("arnRegion = %v, %v", l, ok)
	}
	if _, ok := arnRegion("arn:aws:s3:::bucket"); ok {
		t.Error("an S3 ARN has no region")
	}
}
