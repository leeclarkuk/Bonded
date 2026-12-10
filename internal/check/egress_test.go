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

// egressRun is a boundary over namespace app, with the namespace's
// labels and extra boundary spec, plus body. OpenEgress findings are
// kept.
func egressRun(t *testing.T, nsLabels, spec, body string) *Report {
	t.Helper()
	head := "apiVersion: v1\nkind: Namespace\nmetadata: {name: app, labels: {" + nsLabels + "}}\n---\n" +
		"apiVersion: bonded.dev/v1alpha1\nkind: DataBoundary\nmetadata: {name: b, namespace: app}\n" +
		"spec: {regions: [GB], cluster: {region: aws/eu-west-2}" + spec + "}\n---\n"
	p := filepath.Join(t.TempDir(), "m.yaml")
	if err := os.WriteFile(p, []byte(head+body), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := load.Files([]string{p}, "default")
	if err != nil {
		t.Fatal(err)
	}
	rep := Run(in)
	if len(rep.Warnings) != 0 {
		t.Fatalf("warnings: %v", rep.Warnings)
	}
	return rep
}

func blocked(r *Report) []string {
	var out []string
	for _, b := range r.Boundaries[0].Blocked {
		out = append(out, b.From+" → "+b.To+" by "+strings.Join(b.By, ", "))
	}
	return out
}

func np(name, selector, egress string) string {
	return "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: " + name + ", namespace: app}\n" +
		"spec:\n  podSelector: " + selector + "\n  policyTypes: [Egress]\n  egress: " + egress + "\n---\n"
}

func cnp(name, ns, selector, rules string) string {
	kind := "CiliumNetworkPolicy"
	meta := "{name: " + name + ", namespace: " + ns + "}"
	if ns == "" {
		kind, meta = "CiliumClusterwideNetworkPolicy", "{name: "+name+"}"
	}
	return "apiVersion: cilium.io/v2\nkind: " + kind + "\nmetadata: " + meta + "\n" +
		"spec:\n  endpointSelector: " + selector + "\n" + rules + "\n---\n"
}

// a calls OpenAI directly, which is outside the boundary.
var openai = app("a", "{name: OPENAI_API_KEY, value: k}", "")

const (
	leaves = "Egress api.openai.com"
	open   = "OpenEgress Deployment/app/a"
)

func TestEgressPolicy(t *testing.T) {
	dns := `{to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}, podSelector: {matchLabels: {k8s-app: kube-dns}}}], ports: [{protocol: UDP, port: 53}]}`
	for _, c := range []struct {
		name, ns, body string
		want           []string
		blocked        int
	}{
		{"no policy", "", openai, []string{leaves, open}, 0},
		{"deny all", "", openai + np("deny", "{}", "[]"), nil, 1},
		{"pods and DNS only", "", openai + np("deny", "{}", "[{to: [{podSelector: {}}]}, "+dns+"]"), nil, 1},
		{"a CIDR can't be matched to a host", "", openai + np("vpc", "{}", "[{to: [{ipBlock: {cidr: 10.0.0.0/8}}]}]"), []string{leaves}, 0},
		{"everywhere", "", openai + np("all", "{}", "[{to: [{ipBlock: {cidr: 0.0.0.0/0}}]}]"), []string{leaves, open}, 0},
		{"an empty rule allows everything", "", openai + np("all", "{}", "[{}]"), []string{leaves, open}, 0},
		{"other pods only", "", openai + np("deny", "{matchLabels: {app: b}}", "[]"), []string{leaves, open}, 0},
		{"ingress only", "", openai + "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: in, namespace: app}\nspec: {podSelector: {}, ingress: [{}]}\n---\n", []string{leaves, open}, 0},
		{"a label controllers add", "", openai + np("deny", "{matchExpressions: [{key: pod-template-hash, operator: Exists}]}", "[]"), []string{leaves}, 0},
		{"allows add up", "", openai + np("deny", "{}", "[]") + np("out", "{matchLabels: {app: a}}", "[{}]"), []string{leaves, open}, 0},
		{"admin policies aren't read", "", openai + np("deny", "{}", "[]") +
			"apiVersion: policy.networking.k8s.io/v1alpha1\nkind: AdminNetworkPolicy\nmetadata: {name: x}\nspec: {priority: 1, subject: {namespaces: {}}}\n---\n",
			[]string{leaves}, 0},

		{"Cilium FQDN", "", openai + cnp("p", "app", "{}", "  egress: [{toFQDNs: [{matchName: api.openai.com}]}]"), []string{leaves}, 0},
		{"Cilium FQDN pattern", "", openai + cnp("p", "app", "{}", `  egress: [{toFQDNs: [{matchPattern: "*.openai.com"}]}]`), []string{leaves}, 0},
		{"Cilium other FQDN", "", openai + cnp("p", "app", "{}", `  egress: [{toFQDNs: [{matchPattern: "*.example.com"}]}]`), nil, 1},
		{"Cilium FQDN for every host", "", openai + cnp("p", "app", "{}", `  egress: [{toFQDNs: [{matchPattern: "*"}]}]`), []string{leaves, open}, 0},
		{"Cilium deny all", "", openai + cnp("p", "app", "{}", "  egress: [{}]"), nil, 1},
		{"Cilium world", "", openai + cnp("p", "app", "{}", "  egress: [{toEntities: [world]}]"), []string{leaves, open}, 0},
		{"Cilium cluster", "", openai + cnp("p", "app", "{}", "  egress: [{toEntities: [cluster]}]"), nil, 1},
		{"Cilium ports only", "", openai + cnp("p", "app", "{}", "  egress: [{toPorts: [{ports: [{port: \"443\"}]}]}]"), []string{leaves, open}, 0},
		{"Cilium deny wins", "", openai + cnp("p", "app", "{}", "  egress: [{toEntities: [all]}]\n  egressDeny: [{toEntities: [world]}]"), nil, 1},
		{"Cilium deny on some ports", "", openai + cnp("p", "app", "{}", "  egress: [{toEntities: [all]}]\n  egressDeny: [{toEntities: [world], toPorts: [{ports: [{port: \"80\"}]}]}]"), []string{leaves}, 0},
		{"Cilium without default deny", "", openai + cnp("p", "app", "{}", "  enableDefaultDeny: {egress: false}\n  egress: [{toEntities: [cluster]}]"), []string{leaves, open}, 0},
		{"Cilium in another namespace", "", openai + cnp("p", "other", "{}", "  egress: [{}]"), []string{leaves, open}, 0},
		{"Cilium clusterwide by namespace", "", openai + cnp("p", "", "{matchLabels: {k8s:io.kubernetes.pod.namespace: app}}", "  egress: [{toEntities: [cluster]}]"), nil, 1},
		{"Cilium by namespace label", "team: rag", openai + cnp("p", "", "{matchLabels: {io.cilium.k8s.namespace.labels.team: rag}}", "  egress: [{}]"), nil, 1},
		{"Cilium and NetworkPolicy add up", "", openai + np("deny", "{}", "[]") + cnp("p", "app", "{}", "  egress: [{toFQDNs: [{matchName: api.openai.com}]}]"), []string{leaves}, 0},

		{"Istio registry only", "istio-injection: enabled", openai + sidecarCR("REGISTRY_ONLY"), nil, 1},
		{"Istio with a ServiceEntry", "istio-injection: enabled", openai + sidecarCR("REGISTRY_ONLY") + seCR("api.openai.com"), []string{leaves}, 0},
		{"Istio wildcard ServiceEntry", "istio-injection: enabled", openai + sidecarCR("REGISTRY_ONLY") + seCR("*.openai.com"), []string{leaves}, 0},
		{"Istio allow any", "istio-injection: enabled", openai + sidecarCR("ALLOW_ANY"), []string{leaves, open}, 0},
		{"Istio not injected", "", openai + sidecarCR("REGISTRY_ONLY"), []string{leaves, open}, 0},
		{"Istio bypassed", "istio-injection: enabled", app("a", "{name: OPENAI_API_KEY, value: k}", "traffic.sidecar.istio.io/excludeOutboundIPRanges: 0.0.0.0/0") + sidecarCR("REGISTRY_ONLY"), []string{"Egress api.openai.com", "OpenEgress Deployment/app/a"}, 0},
		{"Istio mesh config", "istio.io/rev: stable", openai + "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: istio, namespace: istio-system}\ndata:\n  mesh: |\n    outboundTrafficPolicy: {mode: REGISTRY_ONLY}\n---\n", nil, 1},
	} {
		rep := egressRun(t, c.ns, "", c.body)
		if got := tos(rep); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
		if got := blocked(rep); len(got) != c.blocked {
			t.Errorf("%s: blocked = %v, want %d", c.name, got, c.blocked)
		}
	}
}

func sidecarCR(mode string) string {
	return "apiVersion: networking.istio.io/v1\nkind: Sidecar\nmetadata: {name: default, namespace: app}\nspec: {outboundTrafficPolicy: {mode: " + mode + "}}\n---\n"
}

func seCR(host string) string {
	return "apiVersion: networking.istio.io/v1\nkind: ServiceEntry\nmetadata: {name: se, namespace: app}\n" +
		"spec: {hosts: [\"" + host + "\"], location: MESH_EXTERNAL, resolution: DNS, ports: [{number: 443, name: https, protocol: TLS}]}\n---\n"
}

// What a blocked flow names: the flow and the policies that block it.
func TestBlockedNamesThePolicy(t *testing.T) {
	rep := egressRun(t, "", "", openai+np("deny", "{}", "[]"))
	want := []string{"Deployment/app/a → api.openai.com by NetworkPolicy/app/deny"}
	if got := blocked(rep); !reflect.DeepEqual(got, want) {
		t.Fatalf("blocked = %v, want %v", got, want)
	}
	if !rep.Boundaries[0].Inside {
		t.Error("a blocked flow should not fail the check")
	}
}

// A flow through a Service is blocked only if every pod behind it is.
func TestBlockedThroughService(t *testing.T) {
	body := app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://col:4317\"}", "") +
		app("col", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"https://api.honeycomb.io\"}", "") +
		"apiVersion: v1\nkind: Service\nmetadata: {name: col, namespace: app}\nspec: {selector: {app: col}}\n---\n"
	for _, c := range []struct {
		name, allow string
		want        []string
	}{
		{"to the collector", "{app: col}", nil},
		{"elsewhere", "{app: other}", []string{"Deployment/app/a → Service/app/col by NetworkPolicy/app/a"}},
	} {
		rep := egressRun(t, "", "", body+np("a", "{matchLabels: {app: a}}", "[{to: [{podSelector: {matchLabels: "+c.allow+"}}]}]"))
		if got := blocked(rep); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: blocked = %v, want %v", c.name, got, c.want)
		}
	}
}

// Flows from a collector the operator runs are blocked by a policy on its
// selector labels, and not by one on a label it may not set.
func TestCollectorPods(t *testing.T) {
	body := app("a", "{name: OTEL_EXPORTER_OTLP_ENDPOINT, value: \"http://otel-collector:4317\"}", "") +
		collectorCR("otel", "{}", "{otlphttp: {endpoint: \"https://api.honeycomb.io\"}}", "{traces: {receivers: [otlp], exporters: [otlphttp]}}") +
		np("a", "{matchLabels: {app: a}}", "[{to: [{podSelector: {}}]}]")
	for _, c := range []struct {
		name, sel string
		want      []string
	}{
		{"selector label", "{matchLabels: {app.kubernetes.io/component: opentelemetry-collector}}", nil},
		{"a label the operator may not set", "{matchLabels: {app.kubernetes.io/name: otel-collector}}", []string{"Egress api.honeycomb.io"}},
	} {
		rep := egressRun(t, "", "", body+np("col", c.sel, "[{to: [{podSelector: {}}]}]"))
		if got := tos(rep); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
}

// A bucket has no host name a policy can match, but a rule that reaches
// no host outside the cluster still blocks it.
func TestBlockedBucket(t *testing.T) {
	body := app("a", "{name: BUCKET, value: us-bucket}", "") +
		"apiVersion: s3.aws.upbound.io/v1beta2\nkind: Bucket\nmetadata: {name: us-bucket}\nspec: {forProvider: {region: us-east-1}}\n---\n"
	for _, c := range []struct {
		name, policy string
		want         []string
	}{
		{"pods only", np("p", "{}", "[{to: [{podSelector: {}}]}]"), nil},
		{"by FQDN", cnp("p", "app", "{}", `  egress: [{toFQDNs: [{matchPattern: "*.amazonaws.com"}]}]`), []string{"Egress Bucket/us-bucket"}},
	} {
		if got := tos(egressRun(t, "", "", body+c.policy)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: findings = %v, want %v", c.name, got, c.want)
		}
	}
}

// Open egress fails the check only when the boundary asks.
func TestRequireEgressPolicy(t *testing.T) {
	body := app("a", "", "")
	if rep := egressRun(t, "", "", body); !rep.Boundaries[0].Inside {
		t.Error("open egress alone should pass by default")
	}
	rep := egressRun(t, "", ", requireEgressPolicy: true", body)
	if rep.Boundaries[0].Inside || !reflect.DeepEqual(tos(rep), []string{open}) {
		t.Errorf("required: inside = %v, findings = %v", rep.Boundaries[0].Inside, tos(rep))
	}
	if rep := egressRun(t, "", ", requireEgressPolicy: true", body+np("deny", "{}", "[]")); !rep.Boundaries[0].Inside {
		t.Error("a workload with an egress policy should pass")
	}
}

func TestFQDN(t *testing.T) {
	for _, c := range []struct {
		pattern, host string
		want          tri
	}{
		{"*.cilium.io", "www.cilium.io", yes},
		{"*.cilium.io", "cilium.io", no},
		{"*.cilium.io", "a.b.cilium.io", no},
		{"**.cilium.io", "a.b.cilium.io", yes},
		{"*cilium.io", "cilium.io", yes},
		{"*cilium.io", "sub.cilium.io", yes},
		{"sub*.cilium.io", "sub1.cilium.io", yes},
		{"*", "anything.example", yes},
		{"API.OpenAI.com.", "api.openai.com", yes},
	} {
		if got := fqdn("", c.pattern, target{host: c.host}); got != c.want {
			t.Errorf("fqdn(%q, %q) = %v, want %v", c.pattern, c.host, got, c.want)
		}
	}
	if fqdn("", "*.cilium.io", sentinel) != no || fqdn("", "*", sentinel) != yes {
		t.Error("only * reaches any host")
	}
}

// The demo's stacks have an egress policy, which blocks none of their
// paths.
func TestDemoEgress(t *testing.T) {
	in, err := load.Files([]string{"../../examples/demo"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range Run(in).Boundaries {
		for _, f := range b.Findings {
			if f.Kind == v1alpha1.FindingOpenEgress {
				t.Errorf("%s: %s", b.Boundary, f.Summary)
			}
		}
		if len(b.Blocked) != 0 {
			t.Errorf("%s: blocked %v", b.Boundary, b.Blocked)
		}
	}
}

func TestEgressTestdata(t *testing.T) {
	in, err := load.Files([]string{"../../testdata/egress"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	rep := Run(in)
	want := []string{"Egress api.openai.com", "OpenEgress Deployment/guarded/reporter"}
	if got := tos(rep); !reflect.DeepEqual(got, want) {
		t.Errorf("findings = %v, want %v", got, want)
	}
	wantBlocked := []string{
		"Deployment/guarded/chat → api.openai.com by NetworkPolicy/guarded/chat-egress",
		"Deployment/guarded/indexer → api.honeycomb.io by Sidecar/guarded/indexer REGISTRY_ONLY",
		"Job/guarded/eval → api.anthropic.com by CiliumClusterwideNetworkPolicy/batch-no-world egressDeny",
	}
	if got := blocked(rep); !reflect.DeepEqual(got, wantBlocked) {
		t.Errorf("blocked = %v\nwant %v", got, wantBlocked)
	}
}
