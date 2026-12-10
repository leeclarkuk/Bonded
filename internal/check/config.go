package check

import (
	"encoding/base64"
	"fmt"
	"sort"

	"github.com/leeclarkuk/Bonded/internal/load"
)

// setting is a string a workload is configured with, and where it came
// from ("env BUCKET", "ConfigMap rag/qdrant").
type setting struct {
	text  string
	where string
}

// config is everything a workload is configured with, from the manifests:
// env values, command and args, and the ConfigMaps and Secrets it reads.
type config struct {
	settings []setting
	secrets  map[string]bool // names, in the workload's namespace
}

// podSpec returns a workload's pod spec.
func podSpec(o load.Object) map[string]any {
	spec, _ := o.Raw["spec"].(map[string]any)
	switch o.Kind {
	case "Pod":
		return spec
	case "CronJob":
		jt, _ := spec["jobTemplate"].(map[string]any)
		spec, _ = jt["spec"].(map[string]any)
	}
	tpl, _ := spec["template"].(map[string]any)
	ps, _ := tpl["spec"].(map[string]any)
	return ps
}

func list(m map[string]any, key string) []map[string]any {
	raw, _ := m[key].([]any)
	var out []map[string]any
	for _, r := range raw {
		if mm, ok := r.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

func str(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

// configOf reads a workload's configuration.
func (s *Stack) configOf(o load.Object) config {
	ns := s.NS(o)
	c := config{secrets: map[string]bool{}}
	maps := map[string]bool{}
	ps := podSpec(o)
	for _, ctr := range append(list(ps, "containers"), list(ps, "initContainers")...) {
		for _, key := range []string{"command", "args"} {
			args, _ := ctr[key].([]any)
			for _, a := range args {
				if t, ok := a.(string); ok {
					c.settings = append(c.settings, setting{t, key})
				}
			}
		}
		for _, e := range list(ctr, "env") {
			name := str(e, "name")
			if v := str(e, "value"); v != "" {
				c.settings = append(c.settings, setting{v, "env " + name})
			}
			if n := str(e, "valueFrom", "configMapKeyRef", "name"); n != "" {
				maps[n] = true
			}
			if n := str(e, "valueFrom", "secretKeyRef", "name"); n != "" {
				c.secrets[n] = true
			}
		}
		for _, e := range list(ctr, "envFrom") {
			if n := str(e, "configMapRef", "name"); n != "" {
				maps[n] = true
			}
			if n := str(e, "secretRef", "name"); n != "" {
				c.secrets[n] = true
			}
		}
	}
	for _, v := range list(ps, "volumes") {
		if n := str(v, "configMap", "name"); n != "" {
			maps[n] = true
		}
		if n := str(v, "secret", "secretName"); n != "" {
			c.secrets[n] = true
		}
		proj, _ := v["projected"].(map[string]any)
		for _, src := range list(proj, "sources") {
			if n := str(src, "configMap", "name"); n != "" {
				maps[n] = true
			}
			if n := str(src, "secret", "name"); n != "" {
				c.secrets[n] = true
			}
		}
	}
	// A whole ConfigMap or Secret is read, not only the keys a workload
	// names: the reach is an upper bound.
	for _, cm := range s.In.ByKind("", "ConfigMap") {
		if s.NS(cm) == ns && maps[cm.Name] {
			c.settings = append(c.settings, values(cm, "data", false)...)
		}
	}
	for _, sec := range s.In.ByKind("", "Secret") {
		if s.NS(sec) == ns && c.secrets[sec.Name] {
			c.settings = append(c.settings, values(sec, "stringData", false)...)
			c.settings = append(c.settings, values(sec, "data", true)...)
		}
	}
	return c
}

func values(o load.Object, field string, b64 bool) []setting {
	data, _ := o.Raw[field].(map[string]any)
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []setting
	for _, k := range keys {
		v, _ := data[k].(string)
		if b64 {
			raw, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				continue
			}
			v = string(raw)
		}
		out = append(out, setting{v, fmt.Sprintf("%s %s/%s", o.Kind, o.Name, k)})
	}
	return out
}
