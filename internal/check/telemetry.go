package check

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/region"
)

const otel = "opentelemetry.io"

// content is what traces and logs can hold: prompts and completions in
// span attributes, span events and log bodies, and retrieved documents in
// RAG spans. Metrics hold telemetry only.
const content = flow.Prompt | flow.Document | flow.Telemetry

// signalData is what a pipeline of a signal carries.
func signalData(pipeline string) flow.Data {
	signal, _, _ := strings.Cut(pipeline, "/")
	if signal == "traces" || signal == "logs" {
		return content
	}
	return flow.Telemetry
}

// SDK environment variables, and what the endpoint each names receives.
var sdkEnv = map[string]flow.Data{
	"OTEL_EXPORTER_OTLP_ENDPOINT":         content,
	"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":  content,
	"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":    content,
	"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": flow.Telemetry,
	"LANGFUSE_HOST":                       content,
	"LANGFUSE_BASE_URL":                   content,
	"LANGSMITH_ENDPOINT":                  content,
	"LANGCHAIN_ENDPOINT":                  content,
}

// LLM tracing SDKs send to their vendor's default host when a key or a
// tracing switch is set and no endpoint is.
var sdkDefaults = []struct {
	trigger, endpointVars []string
	host                  string
}{
	{[]string{"LANGFUSE_PUBLIC_KEY"}, []string{"LANGFUSE_HOST", "LANGFUSE_BASE_URL"}, "https://cloud.langfuse.com"},
	{[]string{"LANGSMITH_TRACING", "LANGCHAIN_TRACING_V2"}, []string{"LANGSMITH_ENDPOINT", "LANGCHAIN_ENDPOINT"}, "https://api.smith.langchain.com"},
}

// telemetry follows telemetry from workloads to collectors and on to
// wherever each collector's pipelines export. Bonded doesn't treat any
// processor as removing prompts: they can sit in span attributes, span
// events and log bodies under several conventions, and config can't prove
// every one is gone. A team that relies on redaction records that as an
// exception, with the reason.
func telemetry(s *Stack) {
	type collector struct {
		id, ns string
		cfg    map[string]any
	}
	var collectors []collector
	sidecars := map[string][]string{} // namespace: sidecar collectors

	for _, o := range s.In.ByKind(otel, "OpenTelemetryCollector") {
		ns := s.NS(o)
		id := ID(o, ns)
		s.Graph.Add(flow.Node{ID: id, Loc: s.Cluster, Why: "collector in the cluster"})
		spec, _ := o.Raw["spec"].(map[string]any)
		cfg, ok := spec["config"].(map[string]any)
		if text, isText := spec["config"].(string); isText {
			ok = yaml.Unmarshal([]byte(text), &cfg) == nil
		}
		if !ok {
			s.Graph.Add(flow.Node{ID: id + " config", Unresolved: "collector config can't be read"})
			continue
		}
		if str(spec, "mode") == "sidecar" {
			sidecars[ns] = append(sidecars[ns], id)
		} else {
			for _, suffix := range []string{"-collector", "-collector-headless"} {
				s.aliases[ns+"/"+o.Name+suffix] = id
			}
		}
		collectors = append(collectors, collector{id, ns, cfg})
	}
	// A workload that mounts a collector config is a collector itself.
	self := map[string]bool{}
	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		for _, cm := range s.mountedMaps(o) {
			for _, st := range values(cm, "data", false) {
				var cfg map[string]any
				if yaml.Unmarshal([]byte(st.text), &cfg) == nil && cfg["exporters"] != nil && dig(cfg, "service", "pipelines") != nil {
					collectors = append(collectors, collector{ID(o, s.NS(o)), s.NS(o), cfg})
					self[ID(o, s.NS(o))] = true
				}
			}
		}
	}

	type instrumentation struct{ ns, name, endpoint string }
	var instrumentations []instrumentation
	for _, o := range s.In.ByKind(otel, "Instrumentation") {
		instrumentations = append(instrumentations, instrumentation{s.NS(o), o.Name, str(o.Raw, "spec", "exporter", "endpoint")})
	}

	// Workloads to collectors and tracing backends.
	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		ns := s.NS(o)
		from := ID(o, ns)
		env := map[string]string{}
		ps := podSpec(o)
		for _, ctr := range append(list(ps, "containers"), list(ps, "initContainers")...) {
			for _, e := range list(ctr, "env") {
				env[str(e, "name")] = str(e, "value")
			}
		}
		names := make([]string, 0, len(env))
		for n := range env {
			names = append(names, n)
		}
		sort.Strings(names)
		ann := podAnnotations(o)
		sidecar, _ := ann["sidecar.opentelemetry.io/inject"].(string)
		for _, n := range names {
			d, ok := sdkEnv[n]
			if !ok || env[n] == "" {
				continue
			}
			// localhost is another container in the pod: an injected
			// sidecar or the workload's own collector, both followed
			// on their own.
			if isLocal(region.HostOf(env[n])) && ((sidecar != "" && sidecar != "false") || self[from]) {
				continue
			}
			_ = s.Graph.Link(from, s.telemetryTarget(env[n], ns), d, "env "+n)
		}
		for _, def := range sdkDefaults {
			set := false
			for _, t := range def.trigger {
				set = set || (env[t] != "" && env[t] != "false")
			}
			has := false
			for _, e := range def.endpointVars {
				has = has || env[e] != ""
			}
			if set && !has {
				_ = s.Graph.Link(from, s.Host(def.host), content, "SDK default for "+strings.Join(def.trigger, " or "))
			}
		}
		if v := sidecar; v != "" && v != "false" {
			for _, id := range sidecars[ns] {
				if v == "true" || strings.HasSuffix(id, "/"+v) {
					_ = s.Graph.Link(from, id, content, "sidecar")
				}
			}
		}
		keys := make([]string, 0, len(ann))
		for k := range ann {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v, _ := ann[k].(string)
			if !strings.HasPrefix(k, "instrumentation.opentelemetry.io/inject-") || v == "" || v == "false" {
				continue
			}
			for _, ins := range instrumentations {
				key := ins.ns + "/" + ins.name
				if (v == "true" && ins.ns == ns) || (v == ins.name && ins.ns == ns) || v == key {
					if ins.endpoint == "" {
						id := "Instrumentation/" + key + " endpoint"
						s.Graph.Add(flow.Node{ID: id, Unresolved: "no exporter endpoint, so the SDK's default is used"})
						_ = s.Graph.Link(from, id, content, k)
						continue
					}
					_ = s.Graph.Link(from, s.telemetryTarget(ins.endpoint, ins.ns), content, k)
				}
			}
		}
	}

	// Collectors to their exporters.
	for _, c := range collectors {
		s.collector(c.id, c.ns, c.cfg)
	}
}

func dig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

// mountedMaps returns the ConfigMaps a workload mounts as volumes.
func (s *Stack) mountedMaps(o load.Object) []load.Object {
	names := map[string]bool{}
	for _, v := range list(podSpec(o), "volumes") {
		if n := str(v, "configMap", "name"); n != "" {
			names[n] = true
		}
	}
	var out []load.Object
	for _, cm := range s.In.ByKind("", "ConfigMap") {
		if s.NS(cm) == s.NS(o) && names[cm.Name] {
			out = append(out, cm)
		}
	}
	return out
}

// telemetryTarget places a telemetry endpoint. An in-cluster host must
// lead to a Service in the manifests: a collector Bonded can't see could
// send data anywhere, so one that doesn't is Unresolved.
func (s *Stack) telemetryTarget(endpoint, ns string) string {
	h := region.HostOf(endpoint)
	if isLocal(h) {
		id := "localhost in " + ns
		s.Graph.Add(flow.Node{ID: id, Unresolved: "sends to localhost, a container in the same pod that isn't in the manifests"})
		return id
	}
	for _, e := range s.Boundary.Spec.Endpoints {
		if matches(strings.ToLower(e.Host), h) {
			return s.Host(endpoint)
		}
	}
	if h != "" && region.InCluster(h, func(n string) bool { return s.In.Namespaces[n] }) {
		name, sns, ok := splitService(h, ns)
		if ok {
			if id, found := s.service(name, sns); found {
				return id
			}
			id := "Service/" + sns + "/" + name
			s.Graph.Add(flow.Node{ID: id, Unresolved: "telemetry goes to a Service that isn't in the manifests, so where it goes next is unknown"})
			return id
		}
	}
	return s.Host(endpoint)
}

func isLocal(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0"
}

// Exporters that keep data on the node or inside the collector.
var localExporters = map[string]bool{"debug": true, "logging": true, "nop": true, "file": true, "prometheus": true}

var urlIn = regexp.MustCompile(`https?://[^\s;,"']+`)

// collector follows each pipeline of a collector to its exporters. A
// filelog receiver reads the logs of every pod on its node, so every
// workload reaches a collector that has one.
func (s *Stack) collector(id, ns string, cfg map[string]any) {
	pipelines, _ := dig(cfg, "service", "pipelines").(map[string]any)
	exporters, _ := cfg["exporters"].(map[string]any)
	receivers, _ := cfg["receivers"].(map[string]any)
	connectors, _ := cfg["connectors"].(map[string]any)
	names := make([]string, 0, len(pipelines))
	for n := range pipelines {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, p := range names {
		pl, _ := pipelines[p].(map[string]any)
		data := signalData(p)
		for _, r := range strs(pl["receivers"]) {
			if typ, _, _ := strings.Cut(r, "/"); typ == "filelog" && receivers[r] != nil {
				for _, o := range s.In.Objects {
					if isWorkload(o) {
						_ = s.Graph.Link(ID(o, s.NS(o)), id, content, "pod logs ("+r+" receiver)")
					}
				}
			}
		}
		for _, e := range strs(pl["exporters"]) {
			if _, isConnector := connectors[e]; isConnector {
				continue // feeds another pipeline of this collector, followed on its own
			}
			typ, _, _ := strings.Cut(e, "/")
			if localExporters[typ] {
				continue
			}
			ecfg, _ := exporters[e].(map[string]any)
			via := fmt.Sprintf("%s exporter %s", p, e)
			targets := s.exporterTargets(typ, ecfg, ns)
			if len(targets) == 0 {
				tid := id + " exporter " + e
				s.Graph.Add(flow.Node{ID: tid, Unresolved: "exporter has no endpoint Bonded can read"})
				targets = []string{tid}
			}
			for _, t := range targets {
				_ = s.Graph.Link(id, t, data, via)
			}
		}
	}
}

func strs(v any) []string {
	raw, _ := v.([]any)
	var out []string
	for _, r := range raw {
		if s, ok := r.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// exporterTargets reads where an exporter sends data.
func (s *Stack) exporterTargets(typ string, cfg map[string]any, ns string) []string {
	switch typ {
	case "datadog":
		site := str(cfg, "api", "site")
		if site == "" {
			site = "datadoghq.com"
		}
		return []string{s.Host(site)}
	case "kafka":
		brokers := strs(cfg["brokers"])
		if len(brokers) == 0 {
			return nil
		}
		return s.endpoints(s.kafka, strings.Join(brokers, ","), ns)
	case "awss3":
		bucket := str(cfg, "s3uploader", "s3_bucket")
		if bucket == "" {
			return nil
		}
		if found := s.bucketTargets(bucket); len(found) > 0 {
			return found
		}
		id := "s3://" + bucket
		if l, err := region.Cloud("aws", str(cfg, "s3uploader", "region")); err == nil {
			s.Graph.Add(flow.Node{ID: id, Loc: l, Why: "exporter s3uploader.region"})
		} else {
			s.Graph.Add(flow.Node{ID: id, Unresolved: "bucket not in the manifests and the exporter names no region"})
		}
		return []string{id}
	case "awsxray", "awsemf", "awscloudwatchlogs", "awskinesis":
		id := typ + " (" + str(cfg, "region") + ")"
		if l, err := region.Cloud("aws", str(cfg, "region")); err == nil {
			s.Graph.Add(flow.Node{ID: id, Loc: l, Why: "exporter region"})
		} else {
			id = typ
			s.Graph.Add(flow.Node{ID: id, Unresolved: "exporter has no region, so it follows the collector's AWS settings"})
		}
		return []string{id}
	}
	// Everything else: endpoint keys, and any URL in the config.
	var out []string
	seen := map[string]bool{}
	add := func(endpoint string) {
		if id := s.telemetryTarget(endpoint, ns); !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch v := cfg[k].(type) {
		case string:
			if k == "endpoint" || strings.HasSuffix(k, "_endpoint") {
				add(v)
				continue
			}
			for _, u := range urlIn.FindAllString(v, -1) {
				add(u)
			}
		case []any:
			if k == "endpoints" {
				for _, e := range strs(v) {
					add(e)
				}
			}
		}
	}
	return out
}
