package load

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
)

// Watched are the kinds the sources read, by API group. A nil set means
// every kind in the group. Secrets are left out on purpose: Bonded's
// service account doesn't read them, so settings held only in a Secret
// aren't seen in a cluster.
var Watched = map[string]map[string]bool{
	"":                         {"Pod": true, "ConfigMap": true, "Service": true, "Namespace": true},
	"apps":                     {"Deployment": true, "StatefulSet": true, "DaemonSet": true, "ReplicaSet": true},
	"batch":                    {"Job": true, "CronJob": true},
	"networking.k8s.io":        {"NetworkPolicy": true},
	"bonded.dev":               {v1alpha1.KindDataBoundary: true},
	"s3.aws.upbound.io":        {"Bucket": true, "BucketReplicationConfiguration": true},
	"s3.aws.m.upbound.io":      {"Bucket": true, "BucketReplicationConfiguration": true},
	"rds.aws.upbound.io":       {"Instance": true, "DBInstanceAutomatedBackupsReplication": true},
	"rds.aws.m.upbound.io":     {"Instance": true, "DBInstanceAutomatedBackupsReplication": true},
	"kafka.aws.upbound.io":     {"Cluster": true, "ServerlessCluster": true, "Replicator": true},
	"kafka.aws.m.upbound.io":   {"Cluster": true, "ServerlessCluster": true, "Replicator": true},
	"kafka.strimzi.io":         {"Kafka": true, "KafkaTopic": true, "KafkaMirrorMaker2": true, "KafkaConnect": true, "KafkaConnector": true},
	"opentelemetry.io":         {"OpenTelemetryCollector": true, "Instrumentation": true},
	"aigateway.envoyproxy.io":  {"AIGatewayRoute": true, "AIServiceBackend": true, "MCPRoute": true},
	"gateway.envoyproxy.io":    {"Backend": true},
	"cilium.io":                {"CiliumNetworkPolicy": true, "CiliumClusterwideNetworkPolicy": true},
	"networking.istio.io":      {"Sidecar": true, "ServiceEntry": true},
	"policy.networking.k8s.io": nil,
}

// Reads reports whether the sources read objects of this group and kind.
func Reads(group, kind string) bool {
	kinds, ok := Watched[group]
	return ok && (kinds == nil || kinds[kind])
}

// derived are kinds a controller makes from another object the sources
// already read: a Deployment's ReplicaSets and Pods, a CronJob's Jobs, an
// operator's Deployments and Services. Read from a cluster they would
// count the same workload twice, so one with a controller owner is left
// out, and the cluster reads as its manifests do.
var derived = map[string]bool{
	"Pod": true, "ReplicaSet": true, "Deployment": true, "StatefulSet": true,
	"DaemonSet": true, "Job": true, "Service": true,
}

// Derived reports whether a live object was made by a controller from
// another object.
func Derived(obj map[string]any) bool {
	kind, _ := obj["kind"].(string)
	if !derived[kind] {
		return false
	}
	md, _ := obj["metadata"].(map[string]any)
	refs, _ := md["ownerReferences"].([]any)
	for _, r := range refs {
		if m, ok := r.(map[string]any); ok && m["controller"] == true {
			return true
		}
	}
	return false
}

// Resource is a kind the cluster serves that the sources read.
type Resource struct {
	GVR  schema.GroupVersionResource
	Kind string
}

// Resources finds, by discovery, the resource and preferred version of
// every watched kind the cluster serves. Kinds whose CRD isn't installed
// are left out.
func Resources(disc discovery.DiscoveryInterface) ([]Resource, error) {
	lists, err := disc.ServerPreferredResources()
	if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	var out []Resource
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || !Reads(gv.Group, r.Kind) || !hasVerb(r.Verbs, "list") {
				continue
			}
			out = append(out, Resource{GVR: gv.WithResource(r.Name), Kind: r.Kind})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GVR.String() < out[j].GVR.String() })
	return out, nil
}

func hasVerb(verbs []string, v string) bool {
	for _, x := range verbs {
		if x == v {
			return true
		}
	}
	return false
}

// Snapshot is the objects read from a cluster, in a fixed order.
type Snapshot struct {
	objects  []map[string]any
	origins  []string
	Warnings []string
}

// Live reads every watched kind from a cluster, in parallel.
func Live(ctx context.Context, client dynamic.Interface, res []Resource) (*Snapshot, error) {
	type result struct {
		items []map[string]any
		warn  string
		err   error
	}
	results := make([]result, len(res))
	var wg sync.WaitGroup
	for i, r := range res {
		wg.Add(1)
		go func(i int, r Resource) {
			defer wg.Done()
			list, err := client.Resource(r.GVR).List(ctx, metav1.ListOptions{})
			switch {
			case apierrors.IsNotFound(err):
				return // removed since discovery
			case apierrors.IsForbidden(err):
				results[i].warn = fmt.Sprintf("cannot list %s: its flows are not followed", r.GVR.GroupResource())
				return
			case err != nil:
				results[i].err = fmt.Errorf("list %s: %w", r.GVR.GroupResource(), err)
				return
			}
			for _, it := range list.Items {
				if !Derived(it.Object) {
					results[i].items = append(results[i].items, it.Object)
				}
			}
		}(i, r)
	}
	wg.Wait()
	snap := &Snapshot{}
	for i, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		if r.warn != "" {
			snap.Warnings = append(snap.Warnings, r.warn)
		}
		origin := "live " + res[i].GVR.GroupResource().String()
		for _, o := range r.items {
			snap.objects = append(snap.objects, o)
			snap.origins = append(snap.origins, origin)
		}
	}
	return snap, nil
}

// Input builds the Input the check reads. A DataBoundary in the cluster
// that doesn't decode is a warning here, so one bad boundary doesn't
// stop the rest being checked.
func (s *Snapshot) Input() *Input {
	in := New("default")
	in.Warnings = append(in.Warnings, s.Warnings...)
	for i, o := range s.objects {
		if err := in.Add(o, s.origins[i]); err != nil {
			in.Warnings = append(in.Warnings, err.Error())
		}
	}
	in.Finish()
	return in
}

// ObjectRef names one object.
type ObjectRef struct{ Group, Kind, Namespace, Name string }

// RefOf names a raw object.
func RefOf(obj map[string]any) ObjectRef {
	apiVersion, _ := obj["apiVersion"].(string)
	g, _, ok := strings.Cut(apiVersion, "/")
	if !ok {
		g = ""
	}
	kind, _ := obj["kind"].(string)
	md, _ := obj["metadata"].(map[string]any)
	ns, _ := md["namespace"].(string)
	name, _ := md["name"].(string)
	return ObjectRef{Group: g, Kind: kind, Namespace: ns, Name: name}
}

// Without is the snapshot less one object.
func (s *Snapshot) Without(ref ObjectRef) *Snapshot {
	out := &Snapshot{Warnings: s.Warnings}
	for i, o := range s.objects {
		if RefOf(o) == ref {
			continue
		}
		out.objects = append(out.objects, o)
		out.origins = append(out.origins, s.origins[i])
	}
	return out
}

// With is the snapshot with one object added, or put in place of the one
// of the same name.
func (s *Snapshot) With(obj map[string]any, origin string) *Snapshot {
	ref := RefOf(obj)
	out := &Snapshot{Warnings: s.Warnings}
	placed := false
	for i, o := range s.objects {
		if RefOf(o) == ref {
			if !placed {
				out.objects = append(out.objects, obj)
				out.origins = append(out.origins, origin)
				placed = true
			}
			continue
		}
		out.objects = append(out.objects, o)
		out.origins = append(out.origins, s.origins[i])
	}
	if !placed {
		out.objects = append(out.objects, obj)
		out.origins = append(out.origins, origin)
	}
	return out
}

// Snap makes a snapshot from objects already read, for tests and for
// manifests checked as if they were in a cluster.
func Snap(objects []map[string]any, origin string) *Snapshot {
	s := &Snapshot{}
	for _, o := range objects {
		s.objects = append(s.objects, o)
		s.origins = append(s.origins, origin)
	}
	return s
}
