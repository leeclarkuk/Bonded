package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/check"
	"github.com/leeclarkuk/Bonded/internal/load"
)

// demo reads the demo's manifests as a cluster would hold them.
func demo(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	err := filepath.WalkDir("../../examples/demo", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
		for {
			var obj map[string]any
			if err := dec.Decode(&obj); err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
			if obj != nil {
				out = append(out, obj)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// split takes the one object named out of the demo.
func split(t *testing.T, objs []map[string]any, ref load.ObjectRef) (map[string]any, []map[string]any) {
	t.Helper()
	var found map[string]any
	var rest []map[string]any
	for _, o := range objs {
		if load.RefOf(o) == ref {
			found = o
			continue
		}
		rest = append(rest, o)
	}
	if found == nil {
		t.Fatalf("%v not in the demo", ref)
	}
	return found, rest
}

func review(t *testing.T, wh *Webhook, op admissionv1.Operation, obj map[string]any) *admissionv1.AdmissionResponse {
	t.Helper()
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	r := load.RefOf(obj)
	req := &admissionv1.AdmissionRequest{
		Operation: op, Name: r.Name, Namespace: r.Namespace,
		Kind: metav1.GroupVersionKind{Group: r.Group, Kind: r.Kind},
	}
	if op == admissionv1.Delete {
		req.OldObject.Raw = raw
	} else {
		req.Object.Raw = raw
	}
	return wh.Review(context.Background(), req)
}

func fixed(s *load.Snapshot) Loader {
	return func(context.Context) (*load.Snapshot, error) { return s, nil }
}

func TestWebhookRefusesNewPaths(t *testing.T) {
	objs := demo(t)
	for _, tc := range []struct {
		name  string
		ref   load.ObjectRef
		allow bool
		want  string
	}{
		{"leaky collector", ref("opentelemetry.io", "OpenTelemetryCollector", "rag-leaky", "otel"), false, "api.honeycomb.io"},
		{"leaky replication", ref("s3.aws.upbound.io", "BucketReplicationConfiguration", "", "leaky-vectors-dr"), false, "Bucket/leaky-vectors-dr"},
		{"leaky mirror", ref("kafka.strimzi.io", "KafkaMirrorMaker2", "rag-leaky", "dr"), false, "Cluster/msk-dublin"},
		{"london collector", ref("opentelemetry.io", "OpenTelemetryCollector", "rag-london", "otel"), true, ""},
		{"london mirror", ref("kafka.strimzi.io", "KafkaMirrorMaker2", "rag-london", "dr"), true, ""},
		{"leaky chat, already leaking", ref("apps", "Deployment", "rag-leaky", "chat"), true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj, rest := split(t, objs, tc.ref)
			// The rest of the stack is in place, and leaks as it does; the
			// object is created on top of it.
			wh := &Webhook{Load: fixed(load.Snap(rest, "test")), Shown: 3}
			if tc.ref.Kind == "Deployment" {
				wh.Load = fixed(load.Snap(objs, "test")) // an update to what's there
			}
			resp := review(t, wh, admissionv1.Create, obj)
			if resp.Allowed != tc.allow {
				t.Fatalf("allowed = %v, want %v: %+v", resp.Allowed, tc.allow, resp.Result)
			}
			if !tc.allow && !strings.Contains(resp.Result.Message, tc.want) {
				t.Errorf("message doesn't name %s: %s", tc.want, resp.Result.Message)
			}
		})
	}
}

func TestWebhookDelete(t *testing.T) {
	objs := demo(t)
	// Deleting the egress policy unblocks nothing in the demo's stacks,
	// which open egress doesn't fail unless a boundary requires a policy.
	np := ref("networking.k8s.io", "NetworkPolicy", "rag-london", "default-egress")
	obj, _ := split(t, objs, np)
	wh := &Webhook{Load: fixed(load.Snap(objs, "test"))}
	if resp := review(t, wh, admissionv1.Delete, obj); !resp.Allowed {
		t.Fatalf("delete refused: %s", resp.Result.Message)
	}
	// With requireEgressPolicy set, the same delete leaves the workloads
	// open, and is refused.
	var strict []map[string]any
	for _, o := range objs {
		if load.RefOf(o) == (ref("bonded.dev", "DataBoundary", "rag-london", "uk-only")) {
			o = deepCopy(t, o)
			o["spec"].(map[string]any)["requireEgressPolicy"] = true
		}
		strict = append(strict, o)
	}
	wh = &Webhook{Load: fixed(load.Snap(strict, "test"))}
	resp := review(t, wh, admissionv1.Delete, obj)
	if resp.Allowed || !strings.Contains(resp.Result.Message, "OpenEgress") {
		t.Fatalf("delete allowed, or not for open egress: %+v", resp.Result)
	}
	if !strings.HasPrefix(resp.Result.Message, "bonded: deleting NetworkPolicy rag-london/default-egress would") {
		t.Errorf("message: %s", resp.Result.Message)
	}
}

func deepCopy(t *testing.T, o map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(o)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWebhookBoundary(t *testing.T) {
	wh := &Webhook{Load: func(context.Context) (*load.Snapshot, error) {
		t.Fatal("a DataBoundary is checked without reading the cluster")
		return nil, nil
	}}
	good := map[string]any{
		"apiVersion": "bonded.dev/v1alpha1", "kind": "DataBoundary",
		"metadata": map[string]any{"name": "uk", "namespace": "a", "uid": "1234", "resourceVersion": "9", "managedFields": []any{}},
		"spec":     map[string]any{"regions": []any{"GB"}, "cluster": map[string]any{"region": "aws/eu-west-2"}},
	}
	if resp := review(t, wh, admissionv1.Create, good); !resp.Allowed {
		t.Fatalf("good boundary refused: %s", resp.Result.Message)
	}
	bad := deepCopy(t, good)
	bad["spec"].(map[string]any)["regions"] = []any{"Narnia"}
	if resp := review(t, wh, admissionv1.Update, bad); resp.Allowed {
		t.Fatal("boundary with an unknown region allowed")
	}
}

func TestWebhookFailsClosed(t *testing.T) {
	objs := demo(t)
	obj, _ := split(t, objs, ref("opentelemetry.io", "OpenTelemetryCollector", "rag-london", "otel"))
	wh := &Webhook{Load: func(context.Context) (*load.Snapshot, error) { return nil, errors.New("apiserver down") }}
	if resp := review(t, wh, admissionv1.Create, obj); resp.Allowed || resp.Result.Code != 500 {
		t.Fatalf("allowed with no view of the cluster: %+v", resp)
	}
	// Kinds Bonded doesn't read, and objects a controller made, pass
	// without a read.
	other := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "s", "namespace": "a"}}
	if resp := review(t, wh, admissionv1.Create, other); !resp.Allowed {
		t.Fatal("Secret refused")
	}
	pod := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "p", "namespace": "a",
		"ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "r", "controller": true}}}}
	if resp := review(t, wh, admissionv1.Create, pod); !resp.Allowed {
		t.Fatal("ReplicaSet's Pod refused")
	}
}

func TestServeHTTP(t *testing.T) {
	objs := demo(t)
	obj, rest := split(t, objs, ref("opentelemetry.io", "OpenTelemetryCollector", "rag-leaky", "otel"))
	raw, _ := json.Marshal(obj)
	body, _ := json.Marshal(admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"},
		Request: &admissionv1.AdmissionRequest{UID: "abc", Operation: admissionv1.Create, Name: "otel", Namespace: "rag-leaky",
			Kind: metav1.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"}},
	})
	var rv admissionv1.AdmissionReview
	_ = json.Unmarshal(body, &rv)
	rv.Request.Object.Raw = raw
	body, _ = json.Marshal(rv)

	wh := &Webhook{Load: fixed(load.Snap(rest, "test")), Shown: 3}
	rec := httptest.NewRecorder()
	wh.ServeHTTP(rec, httptest.NewRequest("POST", "/validate", bytes.NewReader(body)))
	var out admissionv1.AdmissionReview
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Response == nil || out.Response.UID != "abc" || out.Response.Allowed || out.Request != nil {
		t.Fatalf("response: %+v", out)
	}
}

func TestStatusFor(t *testing.T) {
	in, err := load.Files([]string{"../../examples/demo"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	rep := check.Run(in)
	then := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now := then.Add(time.Hour)

	leaky := StatusFor(in.Boundaries[0], rep.Boundaries[0], then)
	c := leaky.Conditions[0]
	if c.Type != v1alpha1.ConditionInside || c.Status != "False" || c.Reason != v1alpha1.FindingEgress || leaky.FindingCount != 3 {
		t.Fatalf("leaky: %+v", leaky)
	}
	if !strings.HasPrefix(c.Message, "3 finding(s); worst: all data reach Bucket/leaky-vectors-dr") {
		t.Errorf("message: %s", c.Message)
	}
	london := StatusFor(in.Boundaries[1], rep.Boundaries[1], then)
	if london.Conditions[0].Status != "True" || london.FindingCount != 0 {
		t.Fatalf("london: %+v", london)
	}

	// The transition time stays while the status does, and moves when it
	// changes.
	b := in.Boundaries[1]
	b.Status = london
	if got := StatusFor(b, rep.Boundaries[1], now).Conditions[0].LastTransitionTime; got != then.Format(time.RFC3339) {
		t.Errorf("unchanged status moved its time to %s", got)
	}
	if got := StatusFor(b, rep.Boundaries[0], now).Conditions[0].LastTransitionTime; got != now.Format(time.RFC3339) {
		t.Errorf("changed status kept its time %s", got)
	}
}

func ref(group, kind, ns, name string) load.ObjectRef {
	return load.ObjectRef{Group: group, Kind: kind, Namespace: ns, Name: name}
}

func TestStatusForEmptyScope(t *testing.T) {
	b := v1alpha1.DataBoundary{Metadata: v1alpha1.ObjectMeta{Name: "uk", Namespace: "a"},
		Spec: v1alpha1.DataBoundarySpec{Regions: []string{"GB"}, Cluster: v1alpha1.Cluster{Region: "aws/eu-west-2"},
			Scope: v1alpha1.Scope{Namespaces: []string{"a"}}}}
	in := load.New("default")
	in.Boundaries = []v1alpha1.DataBoundary{b}
	rep := check.Run(in)
	st := StatusFor(b, rep.Boundaries[0], time.Now())
	if c := st.Conditions[0]; c.Status != "Unknown" || c.Reason != "NoWorkloads" || c.Message != "no workloads in a yet, so nothing was followed" {
		t.Fatalf("empty scope: %+v", c)
	}
}
