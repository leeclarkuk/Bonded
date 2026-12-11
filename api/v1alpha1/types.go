// Package v1alpha1 holds Bonded's API type: DataBoundary.
//
// A DataBoundary names the regions a stack's data may live in. Bonded
// follows every path a prompt, embedding or document can take out of the
// stack, from the manifests alone, and reports each one that ends outside
// those regions.
package v1alpha1

// Group and Version of Bonded's API.
const (
	Group      = "bonded.dev"
	Version    = "v1alpha1"
	APIVersion = Group + "/" + Version

	KindDataBoundary = "DataBoundary"
)

// ObjectMeta is the subset of metav1.ObjectMeta Bonded reads.
type ObjectMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Generation  int64             `json:"generation,omitempty"`
}

// DataBoundary is a stack and the regions its data must stay in.
type DataBoundary struct {
	APIVersion string             `json:"apiVersion"`
	Kind       string             `json:"kind"`
	Metadata   ObjectMeta         `json:"metadata"`
	Spec       DataBoundarySpec   `json:"spec"`
	Status     DataBoundaryStatus `json:"status,omitempty"`
}

// DataBoundaryStatus is written by Bonded's controller.
type DataBoundaryStatus struct {
	ObservedGeneration int64       `json:"observedGeneration,omitempty"`
	Conditions         []Condition `json:"conditions,omitempty"`
	// FindingCount is how many findings fail the boundary.
	FindingCount int `json:"findingCount,omitempty"`
	// Blocked is how many flows an egress policy blocks.
	Blocked int `json:"blocked,omitempty"`
	// Findings are the first findings, worst first.
	Findings []Finding `json:"findings,omitempty"`
}

// Condition mirrors metav1.Condition.
type Condition struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// ConditionInside is True when every path the stack's data can take stays
// inside the boundary.
const ConditionInside = "Inside"

// DataBoundarySpec describes the stack and its boundary.
type DataBoundarySpec struct {
	// Description is the boundary in plain words, shown in reports.
	Description string `json:"description,omitempty"`
	// Regions are where data may be stored or processed. Each is a cloud
	// region ("aws/eu-west-2", "azure/uksouth", "gcp/europe-west2") or an
	// ISO country code ("GB"), which allows every region Bonded knows in
	// that country.
	Regions []string `json:"regions"`
	// Cluster is where the stack's own workloads run. Kubernetes manifests
	// don't say, so the boundary does.
	Cluster Cluster `json:"cluster"`
	// Scope is the stack. Every workload in it is a starting point.
	Scope Scope `json:"scope,omitempty"`
	// Endpoints place hosts Bonded can't place by itself.
	Endpoints []Endpoint `json:"endpoints,omitempty"`
	// Exceptions are paths that leave the boundary on purpose.
	Exceptions []Exception `json:"exceptions,omitempty"`
	// RequireEgressPolicy fails the check when a workload in scope has
	// open egress. Otherwise open egress is reported and the check
	// passes.
	RequireEgressPolicy bool `json:"requireEgressPolicy,omitempty"`
}

// Cluster is the Kubernetes cluster the manifests are applied to.
type Cluster struct {
	Region string `json:"region"`
}

// Scope selects the stack's workloads. Namespaces default to the
// DataBoundary's own.
type Scope struct {
	Namespaces []string `json:"namespaces,omitempty"`
}

// Endpoint places a host in a region or a country.
type Endpoint struct {
	Host   string `json:"host"`
	Region string `json:"region"`
}

// Exception accepts a path that leaves the boundary. To is a host or a
// node ("Bucket/vectors-dr"). Data lists the classes accepted; empty means
// all of them.
type Exception struct {
	To     string   `json:"to"`
	Data   []string `json:"data,omitempty"`
	Reason string   `json:"reason"`
}

// Data classes a path can carry.
const (
	DataPrompt    = "prompt"
	DataEmbedding = "embedding"
	DataDocument  = "document"
	DataTelemetry = "telemetry"
)

// Finding kinds.
const (
	// FindingEgress is a path that ends outside the boundary.
	FindingEgress = "Egress"
	// FindingUnresolved is a place Bonded can't locate. The check fails
	// closed on it.
	FindingUnresolved = "Unresolved"
	// FindingExcepted is an Egress that an Exception accepts. It is
	// reported but doesn't fail the check.
	FindingExcepted = "Excepted"
	// FindingOpenEgress is a workload in scope that no egress policy
	// limits, so it could send its data anywhere. It fails the check only
	// when the boundary requires an egress policy.
	FindingOpenEgress = "OpenEgress"
)

// Finding is one path out of the boundary.
type Finding struct {
	Kind    string   `json:"kind"`
	Data    []string `json:"data"`
	To      string   `json:"to"`
	Where   string   `json:"where,omitempty"`
	Summary string   `json:"summary"`
	Path    []string `json:"path"`
	Reason  string   `json:"reason,omitempty"`
}
