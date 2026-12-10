// Package check follows each DataBoundary's stack to everywhere its data
// can go, and reports each place outside the boundary.
package check

import (
	"fmt"
	"sort"
	"strings"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/region"
)

// Result is the verdict for one DataBoundary.
type Result struct {
	Boundary    string             `json:"boundary"`
	Description string             `json:"description,omitempty"`
	Regions     string             `json:"regions"`
	Inside      bool               `json:"inside"`
	Workloads   int                `json:"workloads"`
	Findings    []v1alpha1.Finding `json:"findings,omitempty"`
}

// Report is the verdict for every DataBoundary in the input.
type Report struct {
	Boundaries []Result `json:"boundaries"`
	Warnings   []string `json:"warnings,omitempty"`
}

// Failed reports whether any boundary has a path out of it.
func (r *Report) Failed() bool {
	for _, b := range r.Boundaries {
		if !b.Inside {
			return true
		}
	}
	return false
}

// Stack is one boundary's graph while it is built. Sources add the nodes
// and flows they find in the manifests.
type Stack struct {
	In       *load.Input
	Graph    *flow.Graph
	Boundary v1alpha1.DataBoundary
	Cluster  region.Location
	Warnings []string

	buckets, dbs *index            // set by storage, read by later sources
	kafka        *kafkaIndex       // set by kafka
	extra        []start           // starting points other than workloads, such as gateway routes
	aliases      map[string]string // namespace/name of a Service the manifests don't hold: the node behind it
}

// Source reads one kind of manifest into a stack's graph. Sources run in
// manifest order, so a report is the same on every run.
type Source func(s *Stack)

// sources are run in order for every boundary.
var sources = []Source{workloads, storage, kafka, telemetry, models}

// Run checks every DataBoundary in the input.
func Run(in *load.Input) *Report {
	rep := &Report{Warnings: append([]string{}, in.Warnings...)}
	for _, b := range in.Boundaries {
		res, warnings := boundary(in, b)
		rep.Boundaries = append(rep.Boundaries, res)
		rep.Warnings = append(rep.Warnings, warnings...)
	}
	return rep
}

func boundary(in *load.Input, b v1alpha1.DataBoundary) (Result, []string) {
	// load.Validate has already checked these.
	allowed, _ := region.NewBoundary(b.Spec.Regions)
	cluster, _ := region.Parse(b.Spec.Cluster.Region)

	s := &Stack{In: in, Graph: flow.New(), Boundary: b, Cluster: cluster, aliases: map[string]string{}}
	for _, src := range sources {
		src(s)
	}
	starts := s.starts()
	res := Result{
		Boundary:    "DataBoundary/" + load.Key(b.Metadata),
		Description: b.Spec.Description,
		Regions:     allowed.String(),
		Workloads:   len(starts),
	}
	if len(starts) == 0 {
		res.Findings = append(res.Findings, v1alpha1.Finding{
			Kind:    v1alpha1.FindingUnresolved,
			Data:    flow.All.Names(),
			To:      "scope",
			Summary: "no workloads in namespaces " + strings.Join(b.Spec.Scope.Namespaces, ", ") + ", so nothing was followed",
			Path:    []string{res.Boundary},
		})
	}
	for _, e := range s.Graph.Walk(starts, flow.All, allowed.Contains) {
		res.Findings = append(res.Findings, findings(b, e)...)
	}
	sort.SliceStable(res.Findings, func(i, j int) bool {
		fi, fj := res.Findings[i], res.Findings[j]
		if rank(fi.Kind) != rank(fj.Kind) {
			return rank(fi.Kind) < rank(fj.Kind)
		}
		return fi.To < fj.To
	})
	res.Inside = true
	for _, f := range res.Findings {
		if f.Kind != v1alpha1.FindingExcepted {
			res.Inside = false
		}
	}
	return res, s.Warnings
}

func rank(kind string) int {
	switch kind {
	case v1alpha1.FindingEgress:
		return 0
	case v1alpha1.FindingUnresolved:
		return 1
	}
	return 2
}

// findings turns an exit into an Egress or Unresolved finding, splitting
// off whatever an exception accepts.
func findings(b v1alpha1.DataBoundary, e flow.Exit) []v1alpha1.Finding {
	n := e.Node
	if !n.Loc.Known() {
		return []v1alpha1.Finding{{
			Kind:    v1alpha1.FindingUnresolved,
			Data:    e.Data.Names(),
			To:      n.ID,
			Summary: fmt.Sprintf("%s reach %s, which Bonded can't place: %s", plural(e.Data), n.ID, n.Unresolved),
			Path:    e.Path,
		}}
	}
	var out []v1alpha1.Finding
	left := e.Data
	for _, x := range b.Spec.Exceptions {
		if !matches(x.To, n.ID) {
			continue
		}
		d, _ := flow.ParseData(x.Data)
		if got := left & d; got != 0 {
			out = append(out, v1alpha1.Finding{
				Kind:    v1alpha1.FindingExcepted,
				Data:    got.Names(),
				To:      n.ID,
				Where:   n.Loc.String(),
				Summary: fmt.Sprintf("%s reach %s in %s", plural(got), n.ID, n.Loc),
				Path:    e.Path,
				Reason:  x.Reason,
			})
			left &^= got
		}
	}
	if left != 0 {
		out = append(out, v1alpha1.Finding{
			Kind:    v1alpha1.FindingEgress,
			Data:    left.Names(),
			To:      n.ID,
			Where:   n.Loc.String(),
			Summary: fmt.Sprintf("%s reach %s in %s", plural(left), n.ID, n.Loc),
			Path:    e.Path,
		})
	}
	return out
}

// matches compares an exception's To with a node ID or host, allowing a
// leading "*." for every host under a domain.
func matches(to, id string) bool {
	if rest, ok := strings.CutPrefix(to, "*."); ok {
		return strings.HasSuffix(id, "."+rest)
	}
	return to == id
}

func plural(d flow.Data) string {
	if d == flow.All {
		return "all data"
	}
	var out []string
	for _, n := range d.Names() {
		if n != v1alpha1.DataTelemetry {
			n += "s"
		}
		out = append(out, n)
	}
	return strings.Join(out, ", ")
}

// start is a starting point that isn't a workload, and its namespace.
type start struct{ id, ns string }

// starts are the workloads in scope, and the other starting points the
// sources found there.
func (s *Stack) starts() []string {
	scope := map[string]bool{}
	for _, ns := range s.Boundary.Spec.Scope.Namespaces {
		scope[ns] = true
	}
	var out []string
	for _, o := range s.In.Objects {
		if isWorkload(o) && scope[s.NS(o)] {
			out = append(out, ID(o, s.NS(o)))
		}
	}
	for _, x := range s.extra {
		if scope[x.ns] {
			out = append(out, x.id)
		}
	}
	sort.Strings(out)
	return out
}

// NS is an object's namespace, defaulted.
func (s *Stack) NS(o load.Object) string {
	if o.Namespace != "" {
		return o.Namespace
	}
	return s.In.DefaultNamespace
}

// ID names a node for an object: Kind/namespace/name, or Kind/name when
// ns is empty (cluster-scoped).
func ID(o load.Object, ns string) string {
	if ns == "" {
		return o.Kind + "/" + o.Name
	}
	return o.Kind + "/" + ns + "/" + o.Name
}

// Host adds a node for an external endpoint (a URL, host:port or bare
// host) and returns its ID. The boundary's own endpoints come first, then
// Kubernetes service names, then names that give their region away.
func (s *Stack) Host(endpoint string) string {
	h := region.HostOf(endpoint)
	if h == "" {
		id := "endpoint " + endpoint
		s.Graph.Add(flow.Node{ID: id, Unresolved: "not a URL or host"})
		return id
	}
	for _, e := range s.Boundary.Spec.Endpoints {
		if matches(strings.ToLower(e.Host), h) {
			l, _ := region.Parse(e.Region)
			s.Graph.Add(flow.Node{ID: h, Loc: l, Why: "spec.endpoints"})
			return h
		}
	}
	if region.InCluster(h, func(ns string) bool { return s.In.Namespaces[ns] }) {
		s.Graph.Add(flow.Node{ID: h, Loc: s.Cluster, Why: "service in the cluster"})
		return h
	}
	if l, why, ok := region.Host(h); ok {
		s.Graph.Add(flow.Node{ID: h, Loc: l, Why: why})
		return h
	}
	s.Graph.Add(flow.Node{ID: h, Unresolved: "no region in its name and no spec.endpoints entry"})
	return h
}

// Warn records a warning against the stack.
func (s *Stack) Warn(format string, args ...any) {
	s.Warnings = append(s.Warnings, fmt.Sprintf("%s: ", load.Key(s.Boundary.Metadata))+fmt.Sprintf(format, args...))
}

var workloadKinds = map[string]map[string]bool{
	"":      {"Pod": true},
	"apps":  {"Deployment": true, "StatefulSet": true, "DaemonSet": true, "ReplicaSet": true},
	"batch": {"Job": true, "CronJob": true},
}

func isWorkload(o load.Object) bool { return workloadKinds[o.Group()][o.Kind] }

// workloads adds every workload in the manifests, placed in the cluster.
func workloads(s *Stack) {
	for _, o := range s.In.Objects {
		if isWorkload(o) {
			s.Graph.Add(flow.Node{ID: ID(o, s.NS(o)), Loc: s.Cluster, Why: "runs in the cluster"})
		}
	}
}
