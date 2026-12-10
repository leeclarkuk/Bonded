package check

import (
	"regexp"
	"strings"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/region"
)

// The Crossplane provider-aws groups Bonded reads: cluster-scoped, and the
// namespaced ".m." groups of provider-aws v2.
var (
	s3Groups  = []string{"s3.aws.upbound.io", "s3.aws.m.upbound.io"}
	rdsGroups = []string{"rds.aws.upbound.io", "rds.aws.m.upbound.io"}
)

const externalName = "crossplane.io/external-name"

func byKind(in *load.Input, groups []string, kind string) []load.Object {
	var out []load.Object
	for _, g := range groups {
		out = append(out, in.ByKind(g, kind)...)
	}
	return out
}

// managed is a Crossplane managed resource: its node, its name in AWS and
// its Kubernetes namespace ("" when cluster-scoped).
type managed struct {
	obj   load.Object
	id    string
	name  string
	ns    string
	group string
}

func (s *Stack) managed(o load.Object, nameField string) managed {
	ns := ""
	if strings.Contains(o.Group(), ".m.") {
		ns = s.NS(o)
	}
	m := managed{obj: o, id: ID(o, ns), ns: ns, group: o.Group(), name: o.Name}
	md, _ := o.Raw["metadata"].(map[string]any)
	if n := str(md, "annotations", externalName); n != "" {
		m.name = n
	}
	if nameField != "" {
		if n := str(o.Raw, "spec", "forProvider", nameField); n != "" {
			m.name = n
		}
	}
	return m
}

// place adds a node for a managed resource at its forProvider.region.
func (s *Stack) place(m managed) {
	r := str(m.obj.Raw, "spec", "forProvider", "region")
	if r == "" {
		s.Graph.Add(flow.Node{ID: m.id, Unresolved: "spec.forProvider.region is empty"})
		return
	}
	l, _ := region.Cloud("aws", r)
	s.Graph.Add(flow.Node{ID: m.id, Loc: l, Why: "spec.forProvider.region"})
}

// index finds managed resources by their name in AWS and by their
// namespace/name in Kubernetes ("" namespace when cluster-scoped).
type index struct {
	all    []managed // in manifest order, so output is stable
	byName map[string]managed
	byRef  map[string]managed
}

func newIndex() *index { return &index{byName: map[string]managed{}, byRef: map[string]managed{}} }

func (x *index) add(m managed) {
	x.all = append(x.all, m)
	x.byName[m.name] = m
	x.byRef[m.ns+"/"+m.obj.Name] = m
}

// forProvider is an object's spec.forProvider, or nil.
func forProvider(o load.Object) map[string]any {
	spec, _ := o.Raw["spec"].(map[string]any)
	fp, _ := spec["forProvider"].(map[string]any)
	return fp
}

// lookup resolves field in fields, written as fieldRef ({name,
// namespace}) or as a plain name or ARN. It returns what was written, for
// messages, whether or not it resolves.
func (x *index) lookup(from managed, fields map[string]any, field string) (managed, string, bool) {
	if ref, ok := fields[field+"Ref"].(map[string]any); ok {
		name := str(ref, "name")
		ns := ""
		if from.ns != "" {
			ns = from.ns
			if n := str(ref, "namespace"); n != "" {
				ns = n
			}
		}
		m, ok := x.byRef[ns+"/"+name]
		return m, name, ok
	}
	v, _ := fields[field].(string)
	if v == "" {
		return managed{}, "", false
	}
	name := v
	if strings.HasPrefix(v, "arn:") {
		name = arnName(v)
	}
	m, ok := x.byName[name]
	return m, v, ok
}

// arnName is the resource name in an ARN: "rag-pg" in
// arn:aws:rds:eu-west-2:1:db:rag-pg, "b" in arn:aws:s3:::b, and "c" in
// arn:aws:kafka:eu-west-1:1:cluster/c/uuid.
func arnName(arn string) string {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 {
		return arn
	}
	res := parts[5]
	if typ, rest, ok := strings.Cut(res, "/"); ok && (typ == "cluster" || typ == "replicator") {
		name, _, _ := strings.Cut(rest, "/")
		return name
	}
	return res[strings.LastIndexAny(res, ":/")+1:]
}

// arnRegion places an ARN by its region field, if it has one.
func arnRegion(arn string) (region.Location, bool) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 || parts[3] == "" {
		return region.Location{}, false
	}
	l, err := region.Cloud("aws", parts[3])
	return l, err == nil
}

// bucketTargets returns the buckets text names: any s3:// URI or S3 ARN,
// and any token that is the name of a bucket in the manifests. A URI or
// ARN for a bucket that isn't in the manifests becomes an Unresolved
// node.
func (s *Stack) bucketTargets(text string) []string {
	text = strings.ToLower(text)
	var out []string
	for _, re := range []*regexp.Regexp{s3URI, s3ARN} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			if b, ok := s.buckets.byName[m[1]]; ok {
				out = append(out, b.id)
				continue
			}
			id := "s3://" + m[1]
			s.Graph.Add(flow.Node{ID: id, Unresolved: "bucket not in the manifests, so its region is unknown"})
			out = append(out, id)
		}
	}
	for _, t := range token.FindAllString(text, -1) {
		if b, ok := s.buckets.byName[t]; ok {
			out = append(out, b.id)
		}
	}
	return out
}

var (
	s3URI = regexp.MustCompile(`\bs3a?://([a-z0-9][a-z0-9.\-]{1,61}[a-z0-9])`)
	s3ARN = regexp.MustCompile(`\barn:aws[a-z-]*:s3:::([a-z0-9][a-z0-9.\-]{1,61}[a-z0-9])`)
	token = regexp.MustCompile(`[a-z0-9][a-z0-9.\-]*[a-z0-9]`)
)

// storage adds S3 buckets and their replication, RDS instances, their
// read replicas and their automated backup copies, and links each
// workload to the buckets and databases its configuration names.
func storage(s *Stack) {
	buckets := newIndex()
	for _, o := range byKind(s.In, s3Groups, "Bucket") {
		m := s.managed(o, "")
		s.place(m)
		buckets.add(m)
	}
	dbs := newIndex()
	for _, o := range byKind(s.In, rdsGroups, "Instance") {
		m := s.managed(o, "identifier")
		s.place(m)
		dbs.add(m)
	}
	s.buckets, s.dbs = buckets, dbs
	s.replication(buckets)
	s.replicas(dbs)
	s.backupCopies(dbs)

	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		from := ID(o, s.NS(o))
		c := s.configOf(o)
		linked := map[string]bool{}
		link := func(to, via string) {
			if !linked[to] {
				linked[to] = true
				_ = s.Graph.Connect(from, to, flow.All, via)
			}
		}
		for _, st := range c.settings {
			for _, to := range s.bucketTargets(st.text) {
				link(to, st.where)
			}
		}
		// Crossplane writes a database's endpoint and password to its
		// connection secret; a workload that reads the secret can use it.
		for _, db := range dbs.all {
			name := str(db.obj.Raw, "spec", "writeConnectionSecretToRef", "name")
			ns := str(db.obj.Raw, "spec", "writeConnectionSecretToRef", "namespace")
			if db.ns != "" {
				ns = db.ns
			}
			if name != "" && ns == s.NS(o) && c.secrets[name] {
				link(db.id, "secret "+name)
			}
		}
	}
}

// replication follows each enabled rule of each
// BucketReplicationConfiguration from its bucket to the destination.
func (s *Stack) replication(buckets *index) {
	for _, o := range byKind(s.In, s3Groups, "BucketReplicationConfiguration") {
		self := s.managed(o, "")
		fp := forProvider(o)
		src, name, ok := buckets.lookup(self, fp, "bucket")
		if !ok {
			s.Warn("%s replicates bucket %q, which is not in the manifests", self.id, name)
			continue
		}
		for _, rule := range list(fp, "rule") {
			if st := str(rule, "status"); st != "" && st != "Enabled" {
				continue
			}
			// destination is an object in v1beta2 and a list before it.
			var dests []map[string]any
			if d, ok := rule["destination"].(map[string]any); ok {
				dests = append(dests, d)
			}
			dests = append(dests, list(rule, "destination")...)
			for _, d := range dests {
				dst, name, ok := buckets.lookup(self, d, "bucket")
				to := dst.id
				if !ok {
					if name == "" {
						s.Warn("%s has a rule with no destination bucket", self.id)
						continue
					}
					to = "s3://" + strings.TrimPrefix(name, "arn:aws:s3:::")
					s.Graph.Add(flow.Node{ID: to, Unresolved: "replication destination not in the manifests, so its region is unknown"})
				}
				_ = s.Graph.Link(src.id, to, flow.All, "replication "+self.id)
			}
		}
	}
}

// replicas follows each RDS read replica from its source.
func (s *Stack) replicas(dbs *index) {
	for _, db := range dbs.all {
		fp := forProvider(db.obj)
		src, name, ok := dbs.lookup(db, fp, "replicateSourceDb")
		if !ok {
			if name != "" {
				s.Warn("%s replicates %q, which is not in the manifests", db.id, name)
			}
			continue
		}
		_ = s.Graph.Link(src.id, db.id, flow.All, "read replica")
	}
}

// backupCopies follows each DBInstanceAutomatedBackupsReplication from its
// source instance to the region it copies backups to.
func (s *Stack) backupCopies(dbs *index) {
	for _, o := range byKind(s.In, rdsGroups, "DBInstanceAutomatedBackupsReplication") {
		self := s.managed(o, "")
		s.place(self)
		fp := forProvider(o)
		src, name, ok := dbs.lookup(self, fp, "sourceDbInstanceArn")
		if !ok {
			s.Warn("%s copies backups of %q, which is not in the manifests", self.id, name)
			continue
		}
		_ = s.Graph.Link(src.id, self.id, flow.All, "automated backups")
	}
}
