package load

import "testing"

func obj(apiVersion, kind, name string, owners ...map[string]any) map[string]any {
	md := map[string]any{"name": name, "namespace": "a"}
	if len(owners) > 0 {
		refs := make([]any, len(owners))
		for i, o := range owners {
			refs[i] = o
		}
		md["ownerReferences"] = refs
	}
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}
}

func TestDerived(t *testing.T) {
	ctl := map[string]any{"kind": "ReplicaSet", "name": "chat-1", "controller": true}
	ref := map[string]any{"kind": "ConfigMap", "name": "x"}
	for _, tc := range []struct {
		o    map[string]any
		want bool
	}{
		{obj("v1", "Pod", "chat-1-x", ctl), true},
		{obj("v1", "Pod", "bare"), false},
		{obj("v1", "Pod", "owned-not-controlled", ref), false},
		{obj("apps/v1", "Deployment", "otel-collector", ctl), true},
		{obj("v1", "ConfigMap", "otel-collector", ctl), false}, // read for what it holds
		{obj("kafka.strimzi.io/v1beta2", "KafkaTopic", "t", ctl), false},
	} {
		if got := Derived(tc.o); got != tc.want {
			t.Errorf("%v: Derived = %v, want %v", RefOf(tc.o), got, tc.want)
		}
	}
}

func TestReads(t *testing.T) {
	for _, tc := range []struct {
		group, kind string
		want        bool
	}{
		{"", "Pod", true},
		{"", "Secret", false},
		{"apps", "Deployment", true},
		{"policy.networking.k8s.io", "AdminNetworkPolicy", true},
		{"policy.networking.k8s.io", "BaselineAdminNetworkPolicy", true},
		{"rbac.authorization.k8s.io", "Role", false},
		{"bonded.dev", "DataBoundary", true},
	} {
		if got := Reads(tc.group, tc.kind); got != tc.want {
			t.Errorf("Reads(%q, %q) = %v", tc.group, tc.kind, got)
		}
	}
}

func TestSnapshot(t *testing.T) {
	boundary := map[string]any{
		"apiVersion": "bonded.dev/v1alpha1", "kind": "DataBoundary",
		"metadata": map[string]any{"name": "uk", "namespace": "a", "uid": "u", "resourceVersion": "3", "generation": int64(2),
			"creationTimestamp": "2026-01-01T00:00:00Z", "managedFields": []any{map[string]any{"manager": "kubectl"}}},
		"spec":   map[string]any{"regions": []any{"GB"}, "cluster": map[string]any{"region": "aws/eu-west-2"}},
		"status": map[string]any{"findingCount": int64(1)},
	}
	chat := obj("apps/v1", "Deployment", "chat")
	s := Snap([]map[string]any{boundary, chat}, "test")

	in := s.Input()
	if len(in.Warnings) != 0 || len(in.Boundaries) != 1 {
		t.Fatalf("live boundary didn't decode: %v", in.Warnings)
	}
	if b := in.Boundaries[0]; b.Metadata.Generation != 2 || b.Status.FindingCount != 1 || b.Spec.Scope.Namespaces[0] != "a" {
		t.Errorf("boundary: %+v", b)
	}

	chat2 := obj("apps/v1", "Deployment", "chat")
	chat2["spec"] = "new"
	w := s.With(chat2, "admission").With(obj("v1", "Service", "chat"), "admission")
	if in := w.Input(); len(in.Objects) != 2 || in.Objects[0].Raw["spec"] != "new" {
		t.Errorf("With: %+v", in.Objects)
	}
	if in := s.Without(RefOf(chat)).Input(); len(in.Objects) != 0 || len(in.Boundaries) != 1 {
		t.Errorf("Without: %+v", in.Objects)
	}
	if len(s.Input().Objects) != 1 {
		t.Error("With or Without changed the snapshot they came from")
	}

	bad := obj("bonded.dev/v1alpha1", "DataBoundary", "bad")
	bad["spec"] = map[string]any{"regions": []any{"Narnia"}}
	if in := s.With(bad, "test").Input(); len(in.Boundaries) != 1 || len(in.Warnings) != 1 {
		t.Errorf("a bad boundary should be a warning: %v", in.Warnings)
	}
}
