package check

import (
	"sort"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/region"
)

const (
	aigw  = "aigateway.envoyproxy.io"
	envoy = "gateway.envoyproxy.io"
	// modelHeader is the header an AIGatewayRoute matches the model on.
	modelHeader = "x-ai-eg-model"
)

// envOf returns a workload's env: the values the manifests hold (written
// in the pod spec or read from a ConfigMap), and every name that is set,
// including those read from a Secret, whose values Bonded doesn't see.
func (s *Stack) envOf(o load.Object) (map[string]string, map[string]bool) {
	values, set := map[string]string{}, map[string]bool{}
	ns := s.NS(o)
	cmData := func(name string) map[string]any {
		for _, cm := range s.In.ByKind("", "ConfigMap") {
			if cm.Name == name && s.NS(cm) == ns {
				d, _ := cm.Raw["data"].(map[string]any)
				return d
			}
		}
		return nil
	}
	ps := podSpec(o)
	for _, ctr := range append(list(ps, "containers"), list(ps, "initContainers")...) {
		for _, e := range list(ctr, "envFrom") {
			if n := str(e, "configMapRef", "name"); n != "" {
				for k, v := range cmData(n) {
					values[str(e, "prefix")+k], _ = v.(string)
					set[str(e, "prefix")+k] = true
				}
			}
		}
		for _, e := range list(ctr, "env") {
			n := str(e, "name")
			values[n] = str(e, "value")
			if ref, ok := dig(e, "valueFrom", "configMapKeyRef").(map[string]any); ok {
				values[n], _ = cmData(str(ref, "name"))[str(ref, "key")].(string)
			}
			if values[n] != "" || e["valueFrom"] != nil {
				set[n] = true
			}
		}
	}
	return values, set
}

// models follows prompts from model gateways and SDKs to the models that
// answer them.
func models(s *Stack) {
	s.aiGateway()
	s.liteLLM()
	s.providerSDKs()
}

// aiGateway follows Envoy AI Gateway routes. A route in scope receives
// prompts, so it is a starting point. Each rule's backends are followed to
// their endpoints. On Bedrock the model decides where a request runs: a
// cross-region inference profile can run anywhere in its geography, so a
// rule that names one leads there, and a rule that lets the client choose
// the model is Unresolved.
func (s *Stack) aiGateway() {
	backends := map[string]load.Object{}
	for _, o := range s.In.ByKind(aigw, "AIServiceBackend") {
		backends[s.NS(o)+"/"+o.Name] = o
	}
	for _, o := range s.In.ByKind(aigw, "AIGatewayRoute") {
		ns := s.NS(o)
		route := ID(o, ns)
		s.Graph.Add(flow.Node{ID: route, Loc: s.Cluster, Why: "gateway route in the cluster"})
		s.extra = append(s.extra, start{route, ns})
		spec, _ := o.Raw["spec"].(map[string]any)
		for i, rule := range list(spec, "rules") {
			name := str(rule, "name")
			if name == "" {
				name = "rules[" + strconv.Itoa(i) + "]"
			}
			var matched []string
			for _, m := range list(rule, "matches") {
				for _, h := range list(m, "headers") {
					if strings.EqualFold(str(h, "name"), modelHeader) && str(h, "value") != "" {
						matched = append(matched, str(h, "value"))
					}
				}
			}
			for _, ref := range list(rule, "backendRefs") {
				bns := str(ref, "namespace")
				if bns == "" {
					bns = ns
				}
				if g := str(ref, "group"); g != "" && g != aigw {
					// An InferencePool: model servers in the cluster.
					id := str(ref, "kind") + "/" + bns + "/" + str(ref, "name")
					s.Graph.Add(flow.Node{ID: id, Loc: s.Cluster, Why: "model servers in the cluster"})
					_ = s.Graph.Link(route, id, flow.All, "rule "+name)
					continue
				}
				bid := "AIServiceBackend/" + bns + "/" + str(ref, "name")
				b, ok := backends[bns+"/"+str(ref, "name")]
				if !ok {
					s.Graph.Add(flow.Node{ID: bid, Unresolved: "AIServiceBackend not in the manifests"})
					_ = s.Graph.Link(route, bid, flow.All, "rule "+name)
					continue
				}
				models := matched
				if m := str(ref, "modelNameOverride"); m != "" {
					models = []string{m}
				}
				direct := true // some request goes to the backend's own region
				if strings.HasPrefix(str(b.Raw, "spec", "schema", "name"), "AWS") {
					direct = len(models) == 0
					if len(models) == 0 {
						id := bid + " (model chosen by the client)"
						s.Graph.Add(flow.Node{ID: id, Unresolved: "the client names the model, and a cross-region inference profile would run outside the backend's region"})
						_ = s.Graph.Link(route, id, flow.All, "rule "+name)
					}
					for _, m := range models {
						if id, ok := s.bedrockProfile(m); ok {
							_ = s.Graph.Link(route, id, flow.All, "rule "+name+" through "+bid)
						} else {
							direct = true
						}
					}
				}
				if direct {
					s.Graph.Add(flow.Node{ID: bid, Loc: s.Cluster, Why: "gateway backend"})
					_ = s.Graph.Link(route, bid, flow.All, "rule "+name)
					for _, t := range s.backendTargets(str(b.Raw, "spec", "backendRef", "kind"), str(b.Raw, "spec", "backendRef", "name"), nsOr(str(b.Raw, "spec", "backendRef", "namespace"), bns)) {
						_ = s.Graph.Link(bid, t, flow.All, "backendRef")
					}
				}
			}
		}
	}
	for _, o := range s.In.ByKind(aigw, "MCPRoute") {
		ns := s.NS(o)
		route := ID(o, ns)
		s.Graph.Add(flow.Node{ID: route, Loc: s.Cluster, Why: "MCP route in the cluster"})
		s.extra = append(s.extra, start{route, ns})
		spec, _ := o.Raw["spec"].(map[string]any)
		for _, ref := range list(spec, "backendRefs") {
			for _, t := range s.backendTargets(str(ref, "kind"), str(ref, "name"), nsOr(str(ref, "namespace"), ns)) {
				_ = s.Graph.Link(route, t, flow.All, "MCP backend")
			}
		}
	}
}

func nsOr(ns, def string) string {
	if ns == "" {
		return def
	}
	return ns
}

// bedrockProfile returns a node for a model that is a cross-region
// inference profile, and false for a model that runs in the region it is
// called in.
func (s *Stack) bedrockProfile(model string) (string, bool) {
	loc, profile, why := region.BedrockModel(model)
	if !profile {
		return "", false
	}
	id := "Bedrock " + model
	if why != "" {
		s.Graph.Add(flow.Node{ID: id, Unresolved: why})
	} else {
		s.Graph.Add(flow.Node{ID: id, Loc: loc, Why: "cross-region inference profile"})
	}
	return id, true
}

// backendTargets reads an Envoy Gateway Backend's endpoints, or a
// Service.
func (s *Stack) backendTargets(kind, name, ns string) []string {
	if kind == "Service" {
		if id, ok := s.service(name, ns); ok {
			return []string{id}
		}
		id := "Service/" + ns + "/" + name
		s.Graph.Add(flow.Node{ID: id, Unresolved: "Service not in the manifests"})
		return []string{id}
	}
	for _, o := range s.In.ByKind(envoy, "Backend") {
		if o.Name != name || s.NS(o) != ns {
			continue
		}
		spec, _ := o.Raw["spec"].(map[string]any)
		var out []string
		for _, e := range list(spec, "endpoints") {
			if h := str(e, "fqdn", "hostname"); h != "" {
				out = append(out, s.endpoint(h, ns))
			}
			if a := str(e, "ip", "address"); a != "" {
				out = append(out, s.Host(a))
			}
		}
		if len(out) == 0 {
			id := ID(o, ns)
			s.Graph.Add(flow.Node{ID: id, Unresolved: "Backend has no fqdn or ip endpoint"})
			out = append(out, id)
		}
		return out
	}
	id := "Backend/" + ns + "/" + name
	s.Graph.Add(flow.Node{ID: id, Unresolved: "Backend not in the manifests"})
	return []string{id}
}

// Default hosts of LiteLLM providers that need no api_base.
var providerHosts = map[string]string{
	"openai":    "https://api.openai.com",
	"anthropic": "https://api.anthropic.com",
	"mistral":   "https://api.mistral.ai",
	"cohere":    "https://api.cohere.com",
	"gemini":    "https://generativelanguage.googleapis.com",
}

// liteLLM follows each model in a LiteLLM proxy config that a workload
// mounts, to the provider endpoint it calls.
func (s *Stack) liteLLM() {
	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		ns := s.NS(o)
		from := ID(o, ns)
		env, _ := s.envOf(o)
		for _, cm := range s.mountedMaps(o) {
			for _, st := range values(cm, "data", false) {
				var cfg map[string]any
				if yaml.Unmarshal([]byte(st.text), &cfg) != nil {
					continue
				}
				for _, m := range list(cfg, "model_list") {
					p, _ := m["litellm_params"].(map[string]any)
					via := "LiteLLM model " + str(m, "model_name")
					_ = s.Graph.Connect(from, s.liteLLMTarget(p, env, ns), flow.All, via)
				}
			}
		}
	}
}

// liteLLMTarget places one model of a LiteLLM config. Values written as
// os.environ/NAME are read from the workload's env.
func (s *Stack) liteLLMTarget(p map[string]any, env map[string]string, ns string) string {
	get := func(key string, fallback ...string) string {
		v := str(p, key)
		if name, ok := strings.CutPrefix(v, "os.environ/"); ok {
			v = env[name]
		}
		for _, f := range fallback {
			if v == "" {
				v = env[f]
			}
		}
		return v
	}
	model := get("model")
	provider, rest, ok := strings.Cut(model, "/")
	if !ok {
		provider, rest = "openai", model
	}
	unresolved := func(why string) string {
		id := "LiteLLM " + model
		s.Graph.Add(flow.Node{ID: id, Unresolved: why})
		return id
	}
	if base := get("api_base"); base != "" && provider != "bedrock" && provider != "vertex_ai" {
		return s.endpoint(base, ns)
	}
	switch provider {
	case "bedrock":
		if i := strings.Index(rest, "arn:"); i >= 0 {
			rest = rest[i:]
		} else {
			rest = rest[strings.LastIndex(rest, "/")+1:]
		}
		if id, ok := s.bedrockProfile(rest); ok {
			return id
		}
		if ep := get("aws_bedrock_runtime_endpoint"); ep != "" {
			return s.endpoint(ep, ns)
		}
		r := get("aws_region_name", "AWS_REGION_NAME", "AWS_REGION", "AWS_DEFAULT_REGION")
		if r == "" {
			return unresolved("Bedrock model with no aws_region_name")
		}
		return s.Host("bedrock-runtime." + r + ".amazonaws.com")
	case "vertex_ai":
		loc := get("vertex_location", "VERTEXAI_LOCATION")
		switch loc {
		case "":
			return unresolved("Vertex AI model with no vertex_location")
		case "global":
			id := "aiplatform.googleapis.com (global)"
			s.Graph.Add(flow.Node{ID: id, Loc: region.Location{Country: "GLOBAL"}, Why: "Vertex AI global endpoint"})
			return id
		}
		return s.Host(loc + "-aiplatform.googleapis.com")
	}
	if h, ok := providerHosts[provider]; ok {
		return s.Host(h)
	}
	return unresolved("provider " + provider + " with no api_base")
}

// Provider SDKs called directly: the base URL variable, or the provider's
// default host when only a key is set.
var providerEnv = []struct {
	key, base []string
	host      string
}{
	{[]string{"OPENAI_API_KEY"}, []string{"OPENAI_BASE_URL", "OPENAI_API_BASE"}, "https://api.openai.com"},
	{[]string{"ANTHROPIC_API_KEY"}, []string{"ANTHROPIC_BASE_URL"}, "https://api.anthropic.com"},
	{nil, []string{"AZURE_OPENAI_ENDPOINT"}, ""},
}

func (s *Stack) providerSDKs() {
	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		ns := s.NS(o)
		from := ID(o, ns)
		values, set := s.envOf(o)
		for _, p := range providerEnv {
			linked := false
			for _, b := range p.base {
				if values[b] != "" {
					_ = s.Graph.Connect(from, s.endpoint(values[b], ns), flow.All, "env "+b)
					linked = true
				} else if set[b] {
					id := "env " + b + " in " + from
					s.Graph.Add(flow.Node{ID: id, Unresolved: "set from a Secret or ConfigMap, so the endpoint isn't in the manifests"})
					_ = s.Graph.Connect(from, id, flow.All, "env "+b)
					linked = true
				}
			}
			if linked || p.host == "" {
				continue
			}
			keys := make([]string, 0, len(p.key))
			for _, k := range p.key {
				if set[k] {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			if len(keys) > 0 {
				_ = s.Graph.Connect(from, s.Host(p.host), flow.All, "SDK default for "+strings.Join(keys, ", "))
			}
		}
	}
}
