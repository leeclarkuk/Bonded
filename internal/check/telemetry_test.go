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

func TestTelemetry(t *testing.T) {
	rep := runOn(t, "../../testdata/telemetry")
	f := rep.Boundaries[0].Findings
	type row struct{ kind, to, data string }
	var got []row
	for _, x := range f {
		got = append(got, row{x.Kind, x.To, strings.Join(x.Data, ",")})
	}
	want := []row{
		{v1alpha1.FindingEgress, "api.eu1.honeycomb.io", "telemetry"},
		{v1alpha1.FindingEgress, "api.honeycomb.io", "prompt,document,telemetry"},
		{v1alpha1.FindingEgress, "api.smith.langchain.com", "prompt,document,telemetry"},
		{v1alpha1.FindingEgress, "awsxray (us-west-2)", "prompt,document,telemetry"},
		{v1alpha1.FindingUnresolved, "Service/observability/loki", "prompt,document,telemetry"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %+v\nwant %+v", got, want)
	}
	if len(rep.Warnings) != 0 {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

// otelFixture is a boundary over namespace app plus body.
func otelFixture(t *testing.T, body string, exceptions ...string) *Report {
	t.Helper()
	head := "apiVersion: v1\nkind: Namespace\nmetadata: {name: app}\n---\n" +
		"apiVersion: bonded.dev/v1alpha1\nkind: DataBoundary\nmetadata: {name: b, namespace: app}\n" +
		"spec:\n  regions: [GB]\n  cluster: {region: aws/eu-west-2}\n"
	if len(exceptions) > 0 {
		head += "  exceptions:\n"
		for _, x := range exceptions {
			head += "    - " + x + "\n"
		}
	}
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte(head+"---\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := load.Files([]string{p}, "default")
	if err != nil {
		t.Fatal(err)
	}
	return pathsOnly(Run(in))
}

func app(name, env, annotations string) string {
	return "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: " + name + ", namespace: app}\nspec:\n  template:\n" +
		"    metadata: {labels: {app: " + name + "}, annotations: {" + annotations + "}}\n" +
		"    spec:\n      containers: [{name: c, image: i, env: [" + env + "]}]\n---\n"
}

func collectorCR(name, connectors, exporters, pipelines string) string {
	return "apiVersion: opentelemetry.io/v1beta1\nkind: OpenTelemetryCollector\nmetadata: {name: " + name + ", namespace: app}\n" +
		"spec:\n  config:\n    receivers: {otlp: {protocols: {grpc: {}}}}\n    connectors: " + connectors + "\n" +
		"    exporters: " + exporters + "\n    service: {pipelines: " + pipelines + "}\n---\n"
}

func TestTelemetryRules(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"auto-instrumentation",
			"apiVersion: opentelemetry.io/v1alpha1\nkind: Instrumentation\nmetadata: {name: py, namespace: app}\nspec: {exporter: {endpoint: \"https://api.honeycomb.io\"}}\n---\n" +
				app("a", "", "instrumentation.opentelemetry.io/inject-python: py"),
			[]string{"Egress api.honeycomb.io"}},
		{"localhost with no sidecar", app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://localhost:4317\"}", ""),
			[]string{"Unresolved localhost in app"}},
		{"Langfuse default host", app("a", "{name: LANGFUSE_PUBLIC_KEY, value: pk}", ""),
			[]string{"Egress cloud.langfuse.com"}},
		{"Langfuse self-hosted behind a Service", app("a", "{name: LANGFUSE_PUBLIC_KEY, value: pk}, {name: LANGFUSE_HOST, value: \"http://langfuse:3000\"}", "") +
			app("langfuse", "", "") + "apiVersion: v1\nkind: Service\nmetadata: {name: langfuse, namespace: app}\nspec: {selector: {app: langfuse}, ports: [{port: 3000}]}\n",
			nil},
		{"metrics only", app("a", "{name: OTEL_EXPORTER_OTLP_METRICS_ENDPOINT, value: \"https://api.honeycomb.io\"}", ""),
			[]string{"Egress api.honeycomb.io"}},
		{"ExternalName service", app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://apm:4317\"}", "") +
			"apiVersion: v1\nkind: Service\nmetadata: {name: apm, namespace: app}\nspec: {type: ExternalName, externalName: api.honeycomb.io}\n",
			[]string{"Egress api.honeycomb.io"}},
		{"service with no selector", app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://apm:4317\"}", "") +
			"apiVersion: v1\nkind: Service\nmetadata: {name: apm, namespace: app}\nspec: {ports: [{port: 4317}]}\n",
			[]string{"Unresolved Service/app/apm"}},
		{"exporters inside, connectors skipped", app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://c-collector:4317\"}", "") +
			collectorCR("c", "{spanmetrics: {}}", "{awss3: {s3uploader: {region: eu-west-2, s3_bucket: traces}}, datadog: {api: {site: datadoghq.eu}}}",
				"{traces: {receivers: [otlp], exporters: [awss3, spanmetrics]}, metrics: {receivers: [spanmetrics], exporters: [datadog]}}"),
			[]string{"Egress datadoghq.eu"}},
		{"exporter with no region", app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://c-collector.app.svc:4317\"}", "") +
			collectorCR("c", "{}", "{awsxray: {}}", "{traces: {receivers: [otlp], exporters: [awsxray]}}"),
			[]string{"Unresolved awsxray"}},
	} {
		if got := tos(otelFixture(t, c.body)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
}

// A redaction processor doesn't clear prompts: config can't prove every
// one is gone. Accepting the path is the boundary owner's call, made as an
// exception with a reason.
func TestRedactionIsAnException(t *testing.T) {
	body := app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://c-collector:4317\"}", "") +
		"apiVersion: opentelemetry.io/v1beta1\nkind: OpenTelemetryCollector\nmetadata: {name: c, namespace: app}\nspec:\n  config:\n" +
		"    receivers: {otlp: {protocols: {grpc: {}}}}\n    processors: {redaction: {allow_all_keys: false, allowed_keys: [http.method]}}\n" +
		"    exporters: {otlphttp: {endpoint: \"https://api.honeycomb.io\"}}\n" +
		"    service: {pipelines: {traces: {receivers: [otlp], processors: [redaction], exporters: [otlphttp]}}}\n"
	if got := tos(otelFixture(t, body)); !reflect.DeepEqual(got, []string{"Egress api.honeycomb.io"}) {
		t.Fatalf("redaction should not clear the path: %v", got)
	}
	rep := otelFixture(t, body, `{to: api.honeycomb.io, data: [prompt, document, telemetry], reason: "redaction processor keeps only http.method"}`)
	if rep.Failed() || tos(rep)[0] != "Excepted api.honeycomb.io" {
		t.Fatalf("the exception should accept the path: %v", tos(rep))
	}
}
