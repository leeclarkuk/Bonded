package check

import (
	"strings"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/region"
)

// podLabels returns the labels on a workload's pods.
func podLabels(o load.Object) map[string]any {
	if o.Kind == "Pod" {
		md, _ := o.Raw["metadata"].(map[string]any)
		l, _ := md["labels"].(map[string]any)
		return l
	}
	spec, _ := o.Raw["spec"].(map[string]any)
	if o.Kind == "CronJob" {
		jt, _ := spec["jobTemplate"].(map[string]any)
		spec, _ = jt["spec"].(map[string]any)
	}
	tpl, _ := spec["template"].(map[string]any)
	md, _ := tpl["metadata"].(map[string]any)
	l, _ := md["labels"].(map[string]any)
	return l
}

// podAnnotations returns the annotations on a workload's pods.
func podAnnotations(o load.Object) map[string]any {
	if o.Kind == "Pod" {
		md, _ := o.Raw["metadata"].(map[string]any)
		a, _ := md["annotations"].(map[string]any)
		return a
	}
	spec, _ := o.Raw["spec"].(map[string]any)
	if o.Kind == "CronJob" {
		jt, _ := spec["jobTemplate"].(map[string]any)
		spec, _ = jt["spec"].(map[string]any)
	}
	tpl, _ := spec["template"].(map[string]any)
	md, _ := tpl["metadata"].(map[string]any)
	a, _ := md["annotations"].(map[string]any)
	return a
}

// splitService reads a service host: "name", "name.ns", "name.ns.svc" or
// "name.ns.svc.cluster.local". ns is the namespace of a bare name.
func splitService(host, ns string) (string, string, bool) {
	labels := strings.Split(host, ".")
	switch {
	case len(labels) == 1:
		return labels[0], ns, true
	case len(labels) == 2 || labels[2] == "svc":
		return labels[0], labels[1], true
	}
	return "", "", false
}

// service returns the node for a Kubernetes Service, linked to the
// workloads its selector matches. Collectors the OpenTelemetry operator
// creates have Services that aren't in the manifests; those are in
// s.aliases.
func (s *Stack) service(name, ns string) (string, bool) {
	key := ns + "/" + name
	if id, ok := s.aliases[key]; ok {
		return id, true
	}
	for _, o := range s.In.ByKind("", "Service") {
		if o.Name != name || s.NS(o) != ns {
			continue
		}
		id := ID(o, ns)
		if _, done := s.Graph.Node(id); done {
			return id, true
		}
		spec, _ := o.Raw["spec"].(map[string]any)
		if str(spec, "type") == "ExternalName" {
			s.Graph.Add(flow.Node{ID: id, Loc: s.Cluster, Why: "Service in the cluster"})
			_ = s.Graph.Link(id, s.Host(str(spec, "externalName")), flow.All, "externalName")
			return id, true
		}
		sel, _ := spec["selector"].(map[string]any)
		if len(sel) == 0 {
			// Its endpoints are set by hand, so Bonded can't see where it leads.
			s.Graph.Add(flow.Node{ID: id, Unresolved: "Service has no selector, so where it leads isn't in the manifests"})
			return id, true
		}
		s.Graph.Add(flow.Node{ID: id, Loc: s.Cluster, Why: "Service in the cluster"})
		for _, w := range s.In.Objects {
			if !isWorkload(w) || s.NS(w) != ns {
				continue
			}
			labels := podLabels(w)
			match := true
			for k, v := range sel {
				if labels[k] != v {
					match = false
					break
				}
			}
			if match {
				_ = s.Graph.Link(id, ID(w, ns), flow.All, "selector")
			}
		}
		return id, true
	}
	return "", false
}

// endpoint places an endpoint a workload or gateway sends data to. An
// in-cluster host must lead to a Service in the manifests: a workload
// Bonded can't see could send the data anywhere, so one that doesn't is
// Unresolved.
func (s *Stack) endpoint(endpoint, ns string) string {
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
			s.Graph.Add(flow.Node{ID: id, Unresolved: "data goes to a Service that isn't in the manifests, so where it goes next is unknown"})
			return id
		}
	}
	return s.Host(endpoint)
}
