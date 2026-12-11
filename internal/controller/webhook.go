package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/check"
	"github.com/leeclarkuk/Bonded/internal/load"
)

// Loader reads the cluster's current state.
type Loader func(ctx context.Context) (*load.Snapshot, error)

// Webhook checks a change against the cluster as it is now: the change is
// replayed on a copy of the cluster, and refused if a boundary then has a
// path out that it didn't have before.
//
// Only new Egress findings refuse a change, and new open egress where a
// boundary requires an egress policy. An Unresolved finding doesn't: in
// the middle of a sync, what a workload points at may not exist yet. The
// controller's status shows those.
type Webhook struct {
	Load Loader
	// Shown is how many findings the denial message lists.
	Shown int
}

func (wh *Webhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var review admissionv1.AdmissionReview
	if err := json.Unmarshal(body, &review); err != nil || review.Request == nil {
		http.Error(w, "not an AdmissionReview", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	resp := wh.Review(ctx, review.Request)
	resp.UID = review.Request.UID
	review.Response = resp
	review.Request = nil
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(review)
}

func allow() *admissionv1.AdmissionResponse { return &admissionv1.AdmissionResponse{Allowed: true} }

func deny(code int32, msg string) *admissionv1.AdmissionResponse {
	return &admissionv1.AdmissionResponse{Result: &metav1.Status{
		Status: metav1.StatusFailure, Code: code, Reason: metav1.StatusReasonForbidden, Message: msg}}
}

// Review decides one admission request.
func (wh *Webhook) Review(ctx context.Context, req *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	raw := req.Object.Raw
	if req.Operation == admissionv1.Delete {
		raw = req.OldObject.Raw
	}
	if len(raw) == 0 {
		return allow()
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return deny(http.StatusBadRequest, "bonded: cannot read the object: "+err.Error())
	}
	if md, ok := obj["metadata"].(map[string]any); ok && req.Namespace != "" {
		if ns, _ := md["namespace"].(string); ns == "" {
			md["namespace"] = req.Namespace
		}
	}
	ref := load.RefOf(obj)
	if ref.Group == "bonded.dev" && ref.Kind == v1alpha1.KindDataBoundary {
		// A boundary is checked for what it says, not for what it finds:
		// one that reports a path out is the point of writing it.
		if req.Operation == admissionv1.Delete {
			return allow()
		}
		b, err := load.DecodeBoundary(obj)
		if err == nil {
			err = load.Validate(b)
		}
		if err != nil {
			return deny(http.StatusUnprocessableEntity, "bonded: "+err.Error())
		}
		return allow()
	}
	if !load.Reads(ref.Group, ref.Kind) || load.Derived(obj) {
		return allow()
	}
	snap, err := wh.Load(ctx)
	if err != nil {
		// Fail closed: a change whose effect is unknown is not admitted.
		return deny(http.StatusInternalServerError, "bonded: cannot read the cluster to check this change: "+err.Error())
	}
	after := snap.With(obj, "admission")
	if req.Operation == admissionv1.Delete {
		after = snap.Without(ref)
	}
	added := NewFindings(check.Run(snap.Input()), check.Run(after.Input()))
	if len(added) == 0 {
		return allow()
	}
	return deny(http.StatusForbidden, DenyMessage(req, added, wh.Shown))
}

// Added is a finding a change would add to a boundary.
type Added struct {
	Boundary string
	Finding  v1alpha1.Finding
}

// NewFindings are the Egress and failing OpenEgress findings in after
// that before doesn't have.
func NewFindings(before, after *check.Report) []Added {
	key := func(b string, f v1alpha1.Finding) string {
		return b + "\x00" + f.Kind + "\x00" + f.To + "\x00" + strings.Join(f.Data, ",")
	}
	had := map[string]bool{}
	for _, r := range before.Boundaries {
		for _, f := range r.Findings {
			had[key(r.Boundary, f)] = true
		}
	}
	var out []Added
	for _, r := range after.Boundaries {
		for _, f := range r.Findings {
			if (f.Kind != v1alpha1.FindingEgress && f.Kind != v1alpha1.FindingOpenEgress) || !check.Fails(r, f) {
				continue
			}
			if !had[key(r.Boundary, f)] {
				out = append(out, Added{Boundary: r.Boundary, Finding: f})
			}
		}
	}
	return out
}

// DenyMessage explains a refusal, worst finding first.
func DenyMessage(req *admissionv1.AdmissionRequest, added []Added, shown int) string {
	var b strings.Builder
	verb := map[admissionv1.Operation]string{admissionv1.Create: "creating", admissionv1.Update: "updating", admissionv1.Delete: "deleting"}[req.Operation]
	name := req.Name
	if req.Namespace != "" {
		name = req.Namespace + "/" + name
	}
	fmt.Fprintf(&b, "bonded: %s %s %s would send data out of its boundary:", verb, req.Kind.Kind, name)
	for i, a := range added {
		if shown > 0 && i == shown {
			fmt.Fprintf(&b, " … and %d more (see the DataBoundary's status)", len(added)-shown)
			break
		}
		f := a.Finding
		fmt.Fprintf(&b, " [%d] %s %s: %s", i+1, a.Boundary, f.Kind, f.Summary)
		if f.Kind == v1alpha1.FindingEgress {
			fmt.Fprintf(&b, " via %s", strings.Join(f.Path, " → "))
		}
		b.WriteString(";")
	}
	return strings.TrimSuffix(b.String(), ";")
}
