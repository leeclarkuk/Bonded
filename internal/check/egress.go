package check

import (
	"net/netip"
	"regexp"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
)

// Egress policy removes a flow only when the manifests prove the flow is
// blocked. Every question about a policy has three answers: no, yes, or
// maybe when the manifests don't settle it, and only a definite answer
// removes anything.
type tri int8

const (
	no tri = iota
	maybe
	yes
)

func or(a, b tri) tri {
	if a > b {
		return a
	}
	return b
}

func and(a, b tri) tri {
	if a < b {
		return a
	}
	return b
}

func is(b bool) tri {
	if b {
		return yes
	}
	return no
}

// getter reads a label: its value, and whether it is there.
type getter func(key string) (string, tri)

// pod is what the manifests say about the pods behind a node.
type pod struct {
	ns     string
	labels map[string]string
	// sure says whether a key missing from labels is surely missing. A
	// pod template gives every label but those controllers add; the
	// operator that renders a collector's pods sets only some for sure.
	sure     func(key string) bool
	sa       string // service account, "" when unknown
	ann      map[string]string
	template bool // read from a pod template Bonded can see
	hostNet  bool
}

func (p pod) get(k string) (string, tri) {
	if v, ok := p.labels[k]; ok {
		return v, yes
	}
	if p.sure(k) {
		return "", no
	}
	return "", maybe
}

// Labels a controller or the mesh adds to pods after the template.
var addedLabels = []string{
	"pod-template-hash", "controller-revision-hash", "controller-uid", "job-name",
	"statefulset.kubernetes.io/", "apps.kubernetes.io/", "batch.kubernetes.io/",
	"service.istio.io/", "security.istio.io/", "topology.istio.io/",
}

func templateSure(k string) bool {
	for _, a := range addedLabels {
		if k == a || (strings.HasSuffix(a, "/") && strings.HasPrefix(k, a)) {
			return false
		}
	}
	return true
}

func strmap(m map[string]any) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// target is where a flow goes, as a policy sees it.
// With neither host nor pod it is outside the cluster with no host name
// a policy can match, such as a bucket or a database.
type target struct {
	host string // a host outside the cluster
	pod  *pod   // a pod in the cluster
	any  bool   // any host at all, which only a rule for every host reaches
}

// selector matches a Kubernetes label selector. An empty selector
// matches everything.
func selector(sel map[string]any, get getter) tri {
	out := yes
	ml, _ := sel["matchLabels"].(map[string]any)
	for k, v := range ml {
		want, _ := v.(string)
		got, there := get(k)
		switch there {
		case yes:
			out = and(out, is(got == want))
		default:
			out = and(out, there)
		}
	}
	for _, e := range list(sel, "matchExpressions") {
		k, op := str(e, "key"), str(e, "operator")
		vals := map[string]bool{}
		for _, v := range strs(e["values"]) {
			vals[v] = true
		}
		got, there := get(k)
		var r tri
		switch op {
		case "In":
			r = there
			if there == yes {
				r = is(vals[got])
			}
		case "NotIn":
			switch there {
			case yes:
				r = is(!vals[got])
			case no:
				r = yes
			default:
				r = maybe
			}
		case "Exists":
			r = there
		case "DoesNotExist":
			r = yes - there
		default:
			r = maybe
		}
		out = and(out, r)
	}
	return out
}

// mentions reports whether a selector reads key.
func mentions(sel map[string]any, keys ...string) bool {
	ml, _ := sel["matchLabels"].(map[string]any)
	for _, k := range keys {
		if _, ok := ml[k]; ok {
			return true
		}
		for _, e := range list(sel, "matchExpressions") {
			if str(e, "key") == k {
				return true
			}
		}
	}
	return false
}

type netpol struct {
	id, ns string
	egress bool
	sel    map[string]any
	rules  [][]map[string]any // each rule's peers; nil allows everything
}

type cilium struct {
	id, ns  string // ns is "" for a clusterwide policy
	sel     map[string]any
	isolate bool
	allow   []map[string]any
	deny    []map[string]any
}

type serviceEntry struct {
	ns        string
	hosts     []string
	exportTo  []string
	addresses bool
}

type sidecar struct {
	id, ns string
	sel    map[string]string // nil: the namespace's default
	mode   string
	proxy  bool
}

// egress holds the egress controls in the manifests.
type egress struct {
	s         *Stack
	nps       []netpol
	cil       []cilium
	admin     bool // an AdminNetworkPolicy or similar, which Bonded doesn't read
	ses       []serviceEntry
	sidecars  []sidecar
	mesh      string // the mesh's outboundTrafficPolicy mode
	root      string // the mesh's root namespace
	nsLabels  map[string]map[string]string
	objects   map[string]load.Object
	collector map[string]pod
}

func (s *Stack) readEgress() *egress {
	e := &egress{s: s, root: "istio-system", nsLabels: map[string]map[string]string{}, objects: map[string]load.Object{}, collector: map[string]pod{}}
	for _, o := range s.In.Objects {
		spec, _ := o.Raw["spec"].(map[string]any)
		g := o.Group()
		switch {
		case g == "" && o.Kind == "Namespace":
			md, _ := o.Raw["metadata"].(map[string]any)
			l, _ := md["labels"].(map[string]any)
			e.nsLabels[o.Name] = strmap(l)
		case g == "networking.k8s.io" && o.Kind == "NetworkPolicy":
			e.nps = append(e.nps, readNetpol(o, s.NS(o), spec))
		case g == "cilium.io" && (o.Kind == "CiliumNetworkPolicy" || o.Kind == "CiliumClusterwideNetworkPolicy"):
			ns := ""
			if o.Kind == "CiliumNetworkPolicy" {
				ns = s.NS(o)
			}
			specs := list(o.Raw, "specs")
			if spec != nil {
				specs = append([]map[string]any{spec}, specs...)
			}
			for _, r := range specs {
				if c, ok := readCilium(ID(o, ns), ns, r); ok {
					e.cil = append(e.cil, c)
				}
			}
		case g == "policy.networking.k8s.io":
			e.admin = true
		case g == "networking.istio.io" && o.Kind == "ServiceEntry":
			e.ses = append(e.ses, serviceEntry{ns: s.NS(o), hosts: strs(spec["hosts"]), exportTo: strs(spec["exportTo"]), addresses: len(strs(spec["addresses"])) > 0})
		case g == "networking.istio.io" && o.Kind == "Sidecar":
			sc := sidecar{id: ID(o, s.NS(o)), ns: s.NS(o)}
			if ws, ok := spec["workloadSelector"].(map[string]any); ok {
				l, _ := ws["labels"].(map[string]any)
				sc.sel = strmap(l)
			}
			if otp, ok := spec["outboundTrafficPolicy"].(map[string]any); ok {
				sc.mode = str(otp, "mode")
				_, sc.proxy = otp["egressProxy"]
			}
			e.sidecars = append(e.sidecars, sc)
		case g == "" && o.Kind == "ConfigMap" && o.Name == "istio" && s.NS(o) == "istio-system":
			data, _ := o.Raw["data"].(map[string]any)
			var mesh map[string]any
			if yaml.Unmarshal([]byte(str(data, "mesh")), &mesh) == nil {
				otp, _ := mesh["outboundTrafficPolicy"].(map[string]any)
				e.mesh = str(otp, "mode")
				if r := str(mesh, "rootNamespace"); r != "" {
					e.root = r
				}
			}
		}
	}
	for _, o := range s.In.Objects {
		e.objects[ID(o, s.NS(o))] = o
	}
	return e
}

func readNetpol(o load.Object, ns string, spec map[string]any) netpol {
	np := netpol{id: ID(o, ns), ns: ns}
	np.sel, _ = spec["podSelector"].(map[string]any)
	if np.sel == nil {
		np.sel = map[string]any{}
	}
	types := strs(spec["policyTypes"])
	egress := false
	for _, t := range types {
		egress = egress || t == "Egress"
	}
	rules := list(spec, "egress")
	if len(types) == 0 {
		egress = len(rules) > 0
	}
	np.egress = egress
	np.rules = [][]map[string]any{}
	for _, r := range rules {
		np.rules = append(np.rules, list(r, "to"))
	}
	return np
}

func readCilium(id, ns string, r map[string]any) (cilium, bool) {
	sel, ok := r["endpointSelector"].(map[string]any)
	if !ok {
		return cilium{}, false // a host policy selects nodes, not pods
	}
	c := cilium{id: id, ns: ns, sel: sel, allow: list(r, "egress"), deny: list(r, "egressDeny")}
	c.isolate = len(c.allow) > 0 || len(c.deny) > 0
	if edd, ok := r["enableDefaultDeny"].(map[string]any); ok {
		if v, ok := edd["egress"].(bool); ok && !v {
			c.isolate = false
		}
	}
	return c, true
}

// nsGet reads a namespace's labels. Without the Namespace in the
// manifests only its name label is known.
func (e *egress) nsGet(ns string) getter {
	l, known := e.nsLabels[ns]
	return func(k string) (string, tri) {
		if k == "kubernetes.io/metadata.name" {
			return ns, yes
		}
		if v, ok := l[k]; ok {
			return v, yes
		}
		if known {
			return "", no
		}
		return "", maybe
	}
}

// ciliumGet reads Cilium's view of a pod's labels, where the namespace,
// its labels and the service account are labels too.
func (e *egress) ciliumGet(p *pod) getter {
	return func(k string) (string, tri) {
		k = strings.TrimPrefix(strings.TrimPrefix(k, "k8s:"), "any:")
		switch {
		case strings.Contains(k, ":"):
			return "", maybe // reserved:, cidr: and other sources
		case k == "io.kubernetes.pod.namespace":
			return p.ns, yes
		case k == "io.cilium.k8s.policy.serviceaccount":
			if p.sa == "" {
				return "", maybe
			}
			return p.sa, yes
		case k == "io.cilium.k8s.policy.cluster":
			return "", maybe
		case strings.HasPrefix(k, "io.cilium.k8s.namespace.labels."):
			return e.nsGet(p.ns)(strings.TrimPrefix(k, "io.cilium.k8s.namespace.labels."))
		}
		return p.get(k)
	}
}

const nsKey = "io.kubernetes.pod.namespace"

func (e *egress) ciliumSelects(c cilium, sel map[string]any, p *pod) tri {
	r := selector(sel, e.ciliumGet(p))
	if c.ns != "" && !mentions(sel, nsKey, "k8s:"+nsKey, "any:"+nsKey) {
		r = and(r, is(p.ns == c.ns))
	}
	return r
}

// cidr answers whether a CIDR rule covers a target. A host name can't be
// matched to an address without looking it up, so only 0.0.0.0/0 with no
// exceptions is a definite yes.
func cidr(block string, except []string, t target) tri {
	pfx, err := netip.ParsePrefix(block)
	if err != nil {
		return maybe
	}
	if addr, err := netip.ParseAddr(t.host); err == nil && t.pod == nil {
		if !pfx.Contains(addr) {
			return no
		}
		for _, x := range except {
			if xp, err := netip.ParsePrefix(x); err == nil && xp.Contains(addr) {
				return no
			}
		}
		return yes
	}
	if pfx.Bits() == 0 && len(except) == 0 && t.pod == nil {
		return yes
	}
	return maybe
}

// npPeer answers whether a NetworkPolicy peer allows a target.
func (e *egress) npPeer(np netpol, peer map[string]any, t target) tri {
	if ib, ok := peer["ipBlock"].(map[string]any); ok {
		return cidr(str(ib, "cidr"), strs(ib["except"]), t)
	}
	if t.pod == nil {
		return no // pod and namespace selectors only reach pods
	}
	nsSel, hasNS := peer["namespaceSelector"].(map[string]any)
	podSel, hasPod := peer["podSelector"].(map[string]any)
	r := is(t.pod.ns == np.ns)
	if hasNS {
		r = selector(nsSel, e.nsGet(t.pod.ns))
	}
	if hasPod {
		r = and(r, selector(podSel, t.pod.get))
	}
	return r
}

var entities = map[string]func(t target) tri{
	"all":        func(target) tri { return yes },
	"world":      func(t target) tri { return is(t.pod == nil) },
	"world-ipv4": func(t target) tri { return is(t.pod == nil) },
	"world-ipv6": func(t target) tri { return is(t.pod == nil) },
	"cluster":    func(t target) tri { return is(t.pod != nil) },
	"cluster-mesh": func(t target) tri {
		if t.pod != nil {
			return yes
		}
		return maybe
	},
}

// ciliumPeer answers whether a Cilium egress rule reaches a target. A
// rule with no peer but ports reaches every destination on those ports;
// an empty rule reaches nothing.
func (e *egress) ciliumPeer(c cilium, r map[string]any, t target, deny bool) tri {
	out, peers := no, false
	for _, sel := range list(r, "toEndpoints") {
		peers = true
		if t.pod != nil {
			out = or(out, e.ciliumSelects(c, sel, t.pod))
		} else if strings.Contains(strings.Join(keys(sel), " "), "reserved:") {
			out = or(out, maybe)
		}
	}
	for _, b := range strs(r["toCIDR"]) {
		peers = true
		out = or(out, cidr(b, nil, t))
	}
	for _, b := range list(r, "toCIDRSet") {
		peers = true
		if str(b, "cidr") == "" {
			out = or(out, maybe) // a CIDR group Bonded can't see
			continue
		}
		out = or(out, cidr(str(b, "cidr"), strs(b["except"]), t))
	}
	for _, en := range strs(r["toEntities"]) {
		peers = true
		if f, ok := entities[en]; ok {
			out = or(out, f(t))
		} else if t.pod != nil && (en == "init" || en == "unmanaged") {
			out = or(out, maybe)
		} else if !knownEntity[en] {
			out = or(out, maybe)
		}
	}
	for _, f := range list(r, "toFQDNs") {
		peers = true
		if t.pod == nil {
			out = or(out, fqdn(str(f, "matchName"), str(f, "matchPattern"), t))
		}
	}
	if _, ok := r["toServices"]; ok {
		peers = true
		out = or(out, maybe)
	}
	if _, ok := r["toGroups"]; ok {
		peers = true
		if t.pod == nil {
			out = or(out, maybe)
		}
	}
	if _, ok := r["toNodes"]; ok {
		peers = true
		if t.pod != nil {
			out = or(out, maybe)
		}
	}
	_, ports := r["toPorts"]
	_, icmps := r["icmps"]
	if !peers && (ports || icmps) {
		out = yes
	}
	if deny && (ports || icmps) {
		out = and(out, maybe) // denies some ports only
	}
	return out
}

var knownEntity = map[string]bool{"host": true, "remote-node": true, "health": true, "init": true, "ingress": true, "unmanaged": true, "kube-apiserver": true, "none": true}

func keys(sel map[string]any) []string {
	var out []string
	ml, _ := sel["matchLabels"].(map[string]any)
	for k := range ml {
		out = append(out, k)
	}
	for _, e := range list(sel, "matchExpressions") {
		out = append(out, str(e, "key"))
	}
	return out
}

// fqdn matches a toFQDNs entry. Only "*" reaches any host. A target with
// no host name may be reached by any entry.
func fqdn(name, pattern string, t target) tri {
	if t.any {
		return is(pattern == "*")
	}
	if t.host == "" {
		return maybe
	}
	h := strings.TrimSuffix(strings.ToLower(t.host), ".")
	if name != "" {
		return is(strings.TrimSuffix(strings.ToLower(name), ".") == h)
	}
	p := strings.TrimSuffix(strings.ToLower(pattern), ".")
	if p == "*" {
		return yes
	}
	var re strings.Builder
	re.WriteString("^")
	if strings.HasPrefix(p, "**.") {
		re.WriteString(`([-a-z0-9_]+\.)+`)
		p = p[3:]
	} else if strings.HasPrefix(p, "*") && !strings.HasPrefix(p, "*.") {
		re.WriteString(`[-a-z0-9_.]*`)
		p = p[1:]
	}
	for i, part := range strings.Split(p, "*") {
		if i > 0 {
			re.WriteString(`[-a-z0-9_]*`)
		}
		re.WriteString(regexp.QuoteMeta(part))
	}
	re.WriteString("$")
	m, err := regexp.MatchString(re.String(), h)
	if err != nil {
		return maybe
	}
	return is(m)
}

// policy answers for NetworkPolicy and Cilium together: Cilium enforces
// both, and their allows add up. It returns whether the pod is isolated
// for egress, whether a rule allows the target, whether a deny rule
// blocks it, and the policies that isolate or deny.
func (e *egress) policy(src *pod, t target) (isolated, allowed, denied tri, by []string) {
	if e.admin {
		return maybe, maybe, no, nil
	}
	for _, np := range e.nps {
		if !np.egress || np.ns != src.ns {
			continue
		}
		sel := selector(np.sel, src.get)
		if sel == no {
			continue
		}
		isolated = or(isolated, sel)
		if sel == yes {
			by = append(by, np.id)
		}
		for _, peers := range np.rules {
			r := yes
			if len(peers) > 0 {
				r = no
				for _, p := range peers {
					r = or(r, e.npPeer(np, p, t))
				}
			}
			allowed = or(allowed, and(sel, r))
		}
	}
	for _, c := range e.cil {
		sel := e.ciliumSelects(c, c.sel, src)
		if sel == no {
			continue
		}
		if c.isolate {
			isolated = or(isolated, sel)
			if sel == yes {
				by = append(by, c.id)
			}
		}
		for _, r := range c.allow {
			allowed = or(allowed, and(sel, e.ciliumPeer(c, r, t, false)))
		}
		for _, r := range c.deny {
			d := and(sel, e.ciliumPeer(c, r, t, true))
			if d == yes && denied != yes {
				by = []string{c.id + " egressDeny"}
			}
			denied = or(denied, d)
		}
	}
	return isolated, allowed, denied, by
}

// registryOnly answers whether Istio's sidecar keeps the pod to the hosts in its
// registry, and what says so. It counts only when the sidecar is surely
// injected and nothing sends traffic around it.
func (e *egress) registryOnly(src *pod) (bool, string) {
	if !src.template || src.hostNet {
		return false, ""
	}
	nsl := e.nsGet(src.ns)
	if v, _ := nsl("istio.io/dataplane-mode"); v == "ambient" || src.labels["istio.io/dataplane-mode"] == "ambient" {
		return false, ""
	}
	inject := no
	v, ok := src.labels["sidecar.istio.io/inject"]
	if !ok {
		v, ok = src.ann["sidecar.istio.io/inject"]
	}
	switch {
	case ok:
		inject = is(v == "true")
	default:
		ni, there := nsl("istio-injection")
		_, rev := nsl("istio.io/rev")
		switch {
		case there == yes:
			inject = is(ni == "enabled")
		case rev == yes:
			inject = yes
		case there == maybe:
			inject = maybe
		}
	}
	if inject != yes {
		return false, ""
	}
	for _, k := range []string{"traffic.sidecar.istio.io/excludeOutboundIPRanges", "traffic.sidecar.istio.io/excludeOutboundPorts"} {
		if src.ann[k] != "" {
			return false, ""
		}
	}
	if v, ok := src.ann["traffic.sidecar.istio.io/includeOutboundIPRanges"]; ok && v != "*" {
		return false, ""
	}
	// The most specific Sidecar applies: one that selects the pod, then
	// the namespace's default, then the root namespace's.
	var chosen *sidecar
	for i := range e.sidecars {
		sc := &e.sidecars[i]
		if sc.ns != src.ns || sc.sel == nil {
			continue
		}
		m := yes
		for k, v := range sc.sel {
			got, there := src.get(k)
			if there == yes {
				m = and(m, is(got == v))
			} else {
				m = and(m, there)
			}
		}
		if m == maybe {
			return false, ""
		}
		if m == yes {
			chosen = sc
			break
		}
	}
	for _, ns := range []string{src.ns, e.root} {
		for i := range e.sidecars {
			if chosen == nil && e.sidecars[i].ns == ns && e.sidecars[i].sel == nil {
				chosen = &e.sidecars[i]
			}
		}
	}
	mode, by := e.mesh, "ConfigMap/istio-system/istio"
	if chosen != nil && chosen.mode != "" {
		mode, by = chosen.mode, chosen.id
	}
	if chosen != nil && chosen.proxy {
		return false, ""
	}
	return mode == "REGISTRY_ONLY", by + " REGISTRY_ONLY"
}

// registered answers whether a ServiceEntry the pod's namespace can see
// may cover the target.
func (e *egress) registered(ns string, t target) bool {
	if t.pod != nil {
		return true // the mesh's own services are always in the registry
	}
	for _, se := range e.ses {
		visible := len(se.exportTo) == 0
		for _, x := range se.exportTo {
			visible = visible || x == "*" || x == ns || (x == "." && se.ns == ns)
		}
		if !visible {
			continue
		}
		if t.any {
			for _, sh := range se.hosts {
				if sh == "*" {
					return true
				}
			}
			continue
		}
		if se.addresses || t.host == "" {
			return true
		}
		h := strings.ToLower(t.host)
		for _, sh := range se.hosts {
			sh = strings.ToLower(sh)
			if sh == "*" || sh == h || (strings.HasPrefix(sh, "*.") && strings.HasSuffix(h, sh[1:])) {
				return true
			}
		}
	}
	return false
}

// sentinel is any host at all.
var sentinel = target{any: true}

// blocks returns what blocks a flow from a pod to a target, or nil.
func (e *egress) blocks(src *pod, t target) []string {
	isolated, allowed, denied, by := e.policy(src, t)
	if denied == yes {
		return by
	}
	if isolated == yes && allowed == no {
		return by
	}
	if on, why := e.registryOnly(src); on && !e.registered(src.ns, t) {
		return []string{why}
	}
	return nil
}

// open reports whether a pod can surely reach any host: no policy
// isolates it, or one allows every destination.
func (e *egress) open(src *pod) bool {
	isolated, allowed, denied, _ := e.policy(src, sentinel)
	if e.admin || denied != no {
		return false
	}
	if isolated != no && allowed != yes {
		return false
	}
	on, _ := e.registryOnly(src)
	return !on || e.registered(src.ns, sentinel)
}

// podOf returns the pods behind a node, if Bonded knows them.
func (e *egress) podOf(id string) (*pod, bool) {
	o, ok := e.objects[id]
	if !ok {
		return nil, false
	}
	ns := e.s.NS(o)
	if isWorkload(o) {
		ps := podSpec(o)
		sa := str(ps, "serviceAccountName")
		if sa == "" {
			sa = "default"
		}
		hn, _ := ps["hostNetwork"].(bool)
		return &pod{ns: ns, labels: strmap(podLabels(o)), sure: templateSure, sa: sa, ann: strmap(podAnnotations(o)), template: true, hostNet: hn}, true
	}
	if o.Group() == "opentelemetry.io" && o.Kind == "OpenTelemetryCollector" {
		spec, _ := o.Raw["spec"].(map[string]any)
		inst := ns + "." + o.Name
		if str(spec, "mode") == "sidecar" || len(inst) > 63 {
			return nil, false
		}
		// The operator's selector labels; it may add others.
		l := map[string]string{
			"app.kubernetes.io/managed-by": "opentelemetry-operator",
			"app.kubernetes.io/instance":   inst,
			"app.kubernetes.io/part-of":    "opentelemetry",
			"app.kubernetes.io/component":  "opentelemetry-collector",
		}
		return &pod{ns: ns, labels: l, sure: func(string) bool { return false }}, true
	}
	return nil, false
}

// targetsOf returns where a flow to a node goes, as policies see it.
func (e *egress) targetsOf(id string) ([]target, bool) {
	if e.s.hosts[id] {
		return []target{{host: id}}, true
	}
	if p, ok := e.podOf(id); ok {
		return []target{{pod: p}}, true
	}
	for _, ix := range []*index{e.s.buckets, e.s.dbs, e.kafkaMSK()} {
		if ix == nil {
			continue
		}
		for _, m := range ix.all {
			if m.id == id {
				return []target{{}}, true
			}
		}
	}
	if o, ok := e.objects[id]; ok && o.Group() == "" && o.Kind == "Service" {
		var out []target
		for _, ed := range e.s.Graph.Out(id) {
			ts, ok := e.targetsOf(ed.To)
			if !ok || (ed.Via != "selector" && ed.Via != "externalName") {
				return nil, false
			}
			out = append(out, ts...)
		}
		return out, len(out) > 0
	}
	return nil, false
}

func (e *egress) kafkaMSK() *index {
	if e.s.kafka == nil {
		return nil
	}
	return e.s.kafka.msk
}

// egressPolicy removes the flows an egress policy blocks, and returns
// them.
func (s *Stack) egressPolicy(e *egress) []flow.Dropped {
	return s.Graph.Prune(func(from string, ed flow.Edge) []string {
		src, ok := e.podOf(from)
		if !ok {
			return nil
		}
		ts, ok := e.targetsOf(ed.To)
		if !ok {
			return nil
		}
		var by []string
		for _, t := range ts {
			b := e.blocks(src, t)
			if b == nil {
				return nil
			}
			by = append(by, b...)
		}
		sort.Strings(by)
		return dedupe(by)
	})
}

func dedupe(in []string) []string {
	var out []string
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}
