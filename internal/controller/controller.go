// Package controller keeps every DataBoundary's status in step with the
// cluster, and serves the admission webhook that refuses a change which
// would send data out of a boundary.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/check"
	"github.com/leeclarkuk/Bonded/internal/load"
)

// MaxStatusFindings caps the findings written to a DataBoundary's status.
const MaxStatusFindings = 20

// BoundaryGVR is the DataBoundary resource.
var BoundaryGVR = schema.GroupVersionResource{Group: "bonded.dev", Version: "v1alpha1", Resource: "databoundaries"}

// Controller rechecks every boundary on change and on a timer.
type Controller struct {
	Client    dynamic.Interface
	Discovery discovery.DiscoveryInterface
	Resync    time.Duration
	Log       *slog.Logger

	// loadMu serialises reads of the cluster, the expensive part.
	loadMu  sync.Mutex
	watchMu sync.Mutex
	watched map[schema.GroupVersionResource]bool
}

// Run blocks until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	trigger := make(chan struct{}, 1)
	poke := func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}
	tick := time.NewTicker(c.Resync)
	defer tick.Stop()
	poke()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-trigger:
			// Let a burst of changes, such as an Argo CD sync, settle.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		c.watchAll(ctx, poke)
		if err := c.reconcile(ctx); err != nil {
			c.Log.Error("reconcile", "err", err)
		}
	}
}

// watchAll starts a watch on every kind the cluster serves that Bonded
// reads and isn't yet watched, so a CRD installed later is picked up.
// Pods and ReplicaSets change all the time and are made from kinds that
// are watched; the timer covers the rest.
func (c *Controller) watchAll(ctx context.Context, poke func()) {
	res, err := load.Resources(c.Discovery)
	if err != nil {
		c.Log.Error("discovery", "err", err)
		return
	}
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	if c.watched == nil {
		c.watched = map[schema.GroupVersionResource]bool{}
	}
	for _, r := range res {
		if r.Kind == "Pod" || r.Kind == "ReplicaSet" || c.watched[r.GVR] {
			continue
		}
		c.watched[r.GVR] = true
		go c.watch(ctx, r.GVR, poke)
	}
}

func (c *Controller) watch(ctx context.Context, gvr schema.GroupVersionResource, poke func()) {
	for ctx.Err() == nil {
		w, err := c.Client.Resource(gvr).Watch(ctx, metav1.ListOptions{})
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			continue
		}
		for range w.ResultChan() {
			poke()
		}
		w.Stop()
	}
}

// Load reads the cluster.
func (c *Controller) Load(ctx context.Context) (*load.Snapshot, error) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	res, err := load.Resources(c.Discovery)
	if err != nil {
		return nil, err
	}
	return load.Live(ctx, c.Client, res)
}

func (c *Controller) reconcile(ctx context.Context) error {
	snap, err := c.Load(ctx)
	if err != nil {
		return err
	}
	in := snap.Input()
	rep := check.Run(in)
	for _, w := range rep.Warnings {
		c.Log.Warn("check", "warning", w)
	}
	for i, b := range in.Boundaries {
		if err := c.writeStatus(ctx, b, rep.Boundaries[i]); err != nil {
			c.Log.Error("status", "boundary", rep.Boundaries[i].Boundary, "err", err)
		}
	}
	return nil
}

// StatusFor builds a DataBoundary's status from its result, keeping the
// condition's transition time when its status hasn't changed.
func StatusFor(b v1alpha1.DataBoundary, r check.Result, now time.Time) v1alpha1.DataBoundaryStatus {
	failing := 0
	for _, f := range r.Findings {
		if check.Fails(r, f) {
			failing++
		}
	}
	cond := v1alpha1.Condition{Type: v1alpha1.ConditionInside, Status: "True", Reason: "Inside",
		Message: fmt.Sprintf("data stays in %s (%d workload(s) followed)", r.Regions, r.Workloads)}
	switch {
	case r.Workloads == 0:
		// Nothing is deployed in scope yet, as at the start of a sync,
		// when the boundary goes first. Not known to be inside or out.
		cond.Status, cond.Reason = "Unknown", "NoWorkloads"
		cond.Message = fmt.Sprintf("no workloads in %s yet, so nothing was followed", strings.Join(b.Spec.Scope.Namespaces, ", "))
	case !r.Inside:
		f := r.Findings[0] // findings are worst first
		cond.Status, cond.Reason = "False", f.Kind
		cond.Message = fmt.Sprintf("%d finding(s); worst: %s via %s", failing, f.Summary, strings.Join(f.Path, " → "))
	}
	cond.LastTransitionTime = now.UTC().Format(time.RFC3339)
	for _, old := range b.Status.Conditions {
		if old.Type == cond.Type && old.Status == cond.Status && old.LastTransitionTime != "" {
			cond.LastTransitionTime = old.LastTransitionTime
		}
	}
	fs := r.Findings
	if len(fs) > MaxStatusFindings {
		fs = fs[:MaxStatusFindings]
	}
	return v1alpha1.DataBoundaryStatus{
		ObservedGeneration: b.Metadata.Generation,
		Conditions:         []v1alpha1.Condition{cond},
		FindingCount:       failing,
		Blocked:            len(r.Blocked),
		Findings:           fs,
	}
}

func (c *Controller) writeStatus(ctx context.Context, b v1alpha1.DataBoundary, r check.Result) error {
	st := StatusFor(b, r, time.Now())
	if reflect.DeepEqual(normalise(st), normalise(b.Status)) {
		return nil
	}
	// A merge patch replaces lists whole, so findings that have gone are
	// cleared; a null clears a field that is now empty.
	patch, err := json.Marshal(map[string]any{"status": map[string]any{
		"observedGeneration": st.ObservedGeneration,
		"conditions":         st.Conditions,
		"findingCount":       st.FindingCount,
		"blocked":            st.Blocked,
		"findings":           st.Findings,
	}})
	if err != nil {
		return err
	}
	_, err = c.Client.Resource(BoundaryGVR).Namespace(b.Metadata.Namespace).
		Patch(ctx, b.Metadata.Name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "bonded"}, "status")
	if err == nil {
		c.Log.Info("status", "boundary", r.Boundary, "inside", r.Inside, "findings", st.FindingCount)
	}
	return err
}

// normalise round-trips a status through JSON so nil and empty slices
// compare equal.
func normalise(s v1alpha1.DataBoundaryStatus) map[string]any {
	raw, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}
