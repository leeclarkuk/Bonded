package check

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/region"
)

const strimzi = "kafka.strimzi.io"

var mskGroups = []string{"kafka.aws.upbound.io", "kafka.aws.m.upbound.io"}

// kafkaIndex finds Kafka clusters: Strimzi clusters by namespace/name,
// MSK clusters by cluster name, and each Strimzi cluster's topics.
type kafkaIndex struct {
	strimzi []strimziCluster
	msk     *index              // by clusterName
	topics  map[string][]string // node: topic names from KafkaTopic objects
}

type strimziCluster struct{ ns, name, id string }

// kafka adds Kafka clusters and the paths out of them: MirrorMaker 2
// mirrors, MSK Replicators and sink connectors. A workload reaches a
// cluster when its configuration names one of the cluster's bootstrap
// addresses.
func kafka(s *Stack) {
	k := &kafkaIndex{msk: newIndex(), topics: map[string][]string{}}
	byName := map[string]string{}
	for _, o := range s.In.ByKind(strimzi, "Kafka") {
		id := ID(o, s.NS(o))
		s.Graph.Add(flow.Node{ID: id, Loc: s.Cluster, Why: "Strimzi cluster in the cluster"})
		k.strimzi = append(k.strimzi, strimziCluster{s.NS(o), o.Name, id})
		byName[s.NS(o)+"/"+o.Name] = id
	}
	for _, kind := range []string{"Cluster", "ServerlessCluster"} {
		for _, o := range byKind(s.In, mskGroups, kind) {
			m := s.managed(o, "clusterName")
			s.place(m)
			k.msk.add(m)
		}
	}
	for _, o := range s.In.ByKind(strimzi, "KafkaTopic") {
		md, _ := o.Raw["metadata"].(map[string]any)
		cluster := str(md, "labels", "strimzi.io/cluster")
		id, ok := byName[s.NS(o)+"/"+cluster]
		if !ok {
			continue
		}
		name := str(o.Raw, "spec", "topicName")
		if name == "" {
			name = o.Name
		}
		k.topics[id] = append(k.topics[id], name)
	}

	for _, o := range s.In.Objects {
		if !isWorkload(o) {
			continue
		}
		from := ID(o, s.NS(o))
		linked := map[string]bool{}
		for _, st := range s.configOf(o).settings {
			for _, t := range token.FindAllString(strings.ToLower(st.text), -1) {
				if to, ok := s.kafkaHost(k, t, s.NS(o)); ok && !linked[to] {
					linked[to] = true
					_ = s.Graph.Connect(from, to, flow.All, st.where)
				}
			}
		}
	}
	s.kafka = k
	s.mirrors(k)
	s.replicators(k)
	s.connectors(k)
}

// kafkaHost returns the cluster a host belongs to: a Strimzi bootstrap or
// brokers service, or an MSK broker or bootstrap host. ns is the
// namespace a bare service name is in.
func (s *Stack) kafkaHost(k *kafkaIndex, host, ns string) (string, bool) {
	labels := strings.Split(host, ".")
	svc := labels[0]
	switch {
	case len(labels) == 1:
	case len(labels) == 2 || labels[2] == "svc":
		ns = labels[1]
	case strings.HasSuffix(host, ".amazonaws.com") &&
		(strings.Contains(host, ".kafka.") || strings.Contains(host, ".kafka-serverless.")):
		// b-1.<cluster name>.<id>.c2.kafka.<region>.amazonaws.com
		if mskBroker.MatchString(svc) {
			if m, ok := k.msk.byName[labels[1]]; ok {
				return m.id, true
			}
		}
		return s.Host(host), true
	default:
		return "", false
	}
	for _, c := range k.strimzi {
		if c.ns != ns {
			continue
		}
		if svc == c.name+"-kafka-bootstrap" || svc == c.name+"-kafka-brokers" ||
			(strings.HasPrefix(svc, c.name+"-kafka-") && strings.HasSuffix(svc, "-bootstrap")) {
			return c.id, true
		}
	}
	return "", false
}

// endpoints resolves a bootstrapServers list. Every entry is a Kafka
// endpoint, so one that isn't a known cluster is placed as a host.
func (s *Stack) endpoints(k *kafkaIndex, servers, ns string) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range strings.Split(servers, ",") {
		e = strings.TrimSpace(strings.ToLower(e))
		if e == "" {
			continue
		}
		host, _, _ := strings.Cut(e, ":")
		id, ok := s.kafkaHost(k, host, ns)
		if !ok {
			id = s.Host(e)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// mirrors follows each KafkaMirrorMaker2 from each mirror's source
// cluster to the target.
func (s *Stack) mirrors(k *kafkaIndex) {
	for _, o := range s.In.ByKind(strimzi, "KafkaMirrorMaker2") {
		ns := s.NS(o)
		self := ID(o, ns)
		spec, _ := o.Raw["spec"].(map[string]any)
		targets := s.endpoints(k, str(spec, "target", "bootstrapServers"), ns)
		if len(targets) == 0 {
			s.Warn("%s has no target bootstrapServers", self)
			continue
		}
		for _, m := range list(spec, "mirrors") {
			sources := s.endpoints(k, str(m, "source", "bootstrapServers"), ns)
			for _, src := range sources {
				via := self + s.topicNote(k, src, str(m, "topicsPattern"), str(m, "topicsExcludePattern"))
				for _, to := range targets {
					if to != src {
						_ = s.Graph.Link(src, to, flow.All, via)
					}
				}
			}
		}
	}
}

// topicNote names the topics in the manifests that a mirror's patterns
// select, for the report. MirrorMaker 2's patterns are Java regexes; Go
// reads the common ones the same way. With no pattern, every topic goes.
func (s *Stack) topicNote(k *kafkaIndex, cluster, include, exclude string) string {
	if include == "" {
		include = ".*"
	}
	in, err := regexp.Compile("^(?:" + include + ")$")
	if err != nil {
		return fmt.Sprintf(" (topics %q)", include)
	}
	var ex *regexp.Regexp
	if exclude != "" {
		if ex, err = regexp.Compile("^(?:" + exclude + ")$"); err != nil {
			ex = nil
		}
	}
	var matched []string
	for _, t := range k.topics[cluster] {
		if in.MatchString(t) && (ex == nil || !ex.MatchString(t)) {
			matched = append(matched, t)
		}
	}
	if len(matched) == 0 {
		return fmt.Sprintf(" (topics %q)", include)
	}
	sort.Strings(matched)
	return ": " + strings.Join(matched, ", ")
}

// replicators follows each MSK Replicator from its source cluster to its
// target. A cluster named by an ARN that isn't in the manifests is placed
// by the region in the ARN.
func (s *Stack) replicators(k *kafkaIndex) {
	for _, o := range byKind(s.In, mskGroups, "Replicator") {
		self := s.managed(o, "replicatorName")
		for _, info := range objects(forProvider(o), "replicationInfoList") {
			src := s.mskRef(k, self, info, "sourceKafkaClusterArn")
			dst := s.mskRef(k, self, info, "targetKafkaClusterArn")
			if src == "" || dst == "" {
				s.Warn("%s has a replication with no source or target cluster", self.id)
				continue
			}
			via := self.id
			var topics []string
			for _, tr := range objects(info, "topicReplication") {
				raw, _ := tr["topicsToReplicate"].([]any)
				for _, t := range raw {
					if t, ok := t.(string); ok {
						topics = append(topics, t)
					}
				}
			}
			if len(topics) > 0 {
				via += fmt.Sprintf(" (topics %s)", strings.Join(topics, ", "))
			}
			_ = s.Graph.Link(src, dst, flow.All, via)
		}
	}
}

func (s *Stack) mskRef(k *kafkaIndex, self managed, fields map[string]any, field string) string {
	m, written, ok := k.msk.lookup(self, fields, field)
	if ok {
		return m.id
	}
	if written == "" {
		return ""
	}
	if l, ok := arnRegion(written); ok {
		s.Graph.Add(flow.Node{ID: written, Loc: l, Why: "region in the ARN"})
	} else {
		s.Graph.Add(flow.Node{ID: written, Unresolved: "MSK cluster not in the manifests"})
	}
	return written
}

// objects reads a field that is an object in one API version and a list
// in another.
func objects(m map[string]any, key string) []map[string]any {
	if o, ok := m[key].(map[string]any); ok {
		return []map[string]any{o}
	}
	return list(m, key)
}

var (
	mskBroker = regexp.MustCompile(`^b-\d+$`)
	bucketKey = regexp.MustCompile(`(^|\.)bucket(\.name)?$`)
	hostKey   = regexp.MustCompile(`(url|uri|endpoint|hosts?|address|servers)(\.name)?$`)
	regionKey = []string{"s3.region", "aws.region", "region"}
)

// connectors follows each KafkaConnector. A sink connector sends what it
// reads from its KafkaConnect's cluster to the buckets and hosts in its
// config. A MirrorMaker 2 source connector copies one cluster to another.
func (s *Stack) connectors(k *kafkaIndex) {
	connects := map[string][]string{} // namespace/name: clusters it reads
	for _, o := range s.In.ByKind(strimzi, "KafkaConnect") {
		connects[s.NS(o)+"/"+o.Name] = s.endpoints(k, str(o.Raw, "spec", "bootstrapServers"), s.NS(o))
	}
	for _, o := range s.In.ByKind(strimzi, "KafkaConnector") {
		ns := s.NS(o)
		self := ID(o, ns)
		md, _ := o.Raw["metadata"].(map[string]any)
		clusters, ok := connects[ns+"/"+str(md, "labels", "strimzi.io/cluster")]
		if !ok {
			s.Warn("%s belongs to a KafkaConnect that isn't in the manifests", self)
			continue
		}
		class := str(o.Raw, "spec", "class")
		cfg := map[string]string{}
		spec, _ := o.Raw["spec"].(map[string]any)
		raw, _ := spec["config"].(map[string]any)
		for key, v := range raw {
			if v, ok := v.(string); ok {
				cfg[key] = v
			}
		}
		if strings.HasSuffix(class, "MirrorSourceConnector") {
			srcs := s.endpoints(k, cfg["source.cluster.bootstrap.servers"], ns)
			dsts := clusters
			if t := cfg["target.cluster.bootstrap.servers"]; t != "" {
				dsts = s.endpoints(k, t, ns)
			}
			for _, src := range srcs {
				for _, dst := range dsts {
					if src != dst {
						_ = s.Graph.Link(src, dst, flow.All, self)
					}
				}
			}
			continue
		}
		_, topics := cfg["topics"]
		_, regex := cfg["topics.regex"]
		if !strings.Contains(strings.ToLower(class), "sink") && !topics && !regex {
			continue // a source connector brings data in
		}
		for _, to := range s.sinkTargets(cfg) {
			for _, from := range clusters {
				_ = s.Graph.Link(from, to, flow.All, self)
			}
		}
	}
}

// sinkTargets reads where a sink connector writes: buckets anywhere in its
// config, a bucket key naming one that isn't in the manifests (placed by
// the config's region, if it has one), and hosts in URL or endpoint keys.
// A schema registry gets schemas, not records, so its URL is skipped.
func (s *Stack) sinkTargets(cfg map[string]string) []string {
	keys := make([]string, 0, len(cfg))
	for key := range cfg {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		v := cfg[key]
		found := s.bucketTargets(v)
		out = append(out, found...)
		lk := strings.ToLower(key)
		switch {
		case bucketKey.MatchString(lk) && len(found) == 0 && v != "":
			id := "s3://" + strings.ToLower(v)
			placed := false
			for _, rk := range regionKey {
				if r := cfg[rk]; r != "" {
					if l, err := region.Cloud("aws", r); err == nil {
						s.Graph.Add(flow.Node{ID: id, Loc: l, Why: "connector config " + rk})
						placed = true
						break
					}
				}
			}
			if !placed {
				s.Graph.Add(flow.Node{ID: id, Unresolved: "bucket not in the manifests and the connector names no region"})
			}
			out = append(out, id)
		case strings.Contains(lk, "schema.registry"):
		case (hostKey.MatchString(lk) || strings.Contains(v, "://")) && !s3URI.MatchString(strings.ToLower(v)):
			for _, part := range strings.Split(v, ",") {
				if part = strings.TrimSpace(part); part != "" {
					out = append(out, s.Host(part))
				}
			}
		}
	}
	return out
}
