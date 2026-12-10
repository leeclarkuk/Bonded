// Package flow is the graph Bonded walks: places data can rest or pass
// through, and the flows between them, each labelled with the classes of
// data it carries.
package flow

import (
	"fmt"
	"sort"
	"strings"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/region"
)

// Data is a set of data classes.
type Data uint8

// The classes. All is what a workload in the stack may hold: Bonded
// doesn't know what a container does with what it reads, so it assumes
// the worst and lets each flow say what it carries.
const (
	Prompt Data = 1 << iota
	Embedding
	Document
	Telemetry

	All = Prompt | Embedding | Document | Telemetry
)

var names = []struct {
	d    Data
	name string
}{
	{Prompt, v1alpha1.DataPrompt},
	{Embedding, v1alpha1.DataEmbedding},
	{Document, v1alpha1.DataDocument},
	{Telemetry, v1alpha1.DataTelemetry},
}

// Names lists the classes in d, in a fixed order.
func (d Data) Names() []string {
	var out []string
	for _, n := range names {
		if d&n.d != 0 {
			out = append(out, n.name)
		}
	}
	return out
}

func (d Data) String() string { return strings.Join(d.Names(), ", ") }

// ParseData reads class names. An empty list is All.
func ParseData(list []string) (Data, error) {
	if len(list) == 0 {
		return All, nil
	}
	var d Data
	for _, s := range list {
		found := false
		for _, n := range names {
			if s == n.name {
				d |= n.d
				found = true
			}
		}
		if !found {
			return 0, fmt.Errorf("unknown data class %q (want prompt, embedding, document or telemetry)", s)
		}
	}
	return d, nil
}

// Node is a place data can be. Exactly one of Loc and Unresolved says
// where it is: Loc when Bonded could place it, Unresolved (the reason)
// when it couldn't.
type Node struct {
	ID         string          `json:"id"`
	Loc        region.Location `json:"location"`
	Why        string          `json:"why,omitempty"`
	Unresolved string          `json:"unresolved,omitempty"`
}

// Edge is a flow out of a node.
type Edge struct {
	To   string
	Data Data
	Via  string // how: "replication", "exporter otlphttp/apm"
	// Net marks a connection the source node opens over the network, which
	// an egress policy on the source's pods can block. Replication between
	// buckets, or a collector reading pod logs from the node, is not one.
	Net bool
}

// Graph holds the nodes and flows of one stack.
type Graph struct {
	nodes map[string]*Node
	out   map[string][]Edge
}

// New returns an empty graph.
func New() *Graph { return &Graph{nodes: map[string]*Node{}, out: map[string][]Edge{}} }

// Add adds a node. If the node is already there, a placed version
// replaces an unplaced one; otherwise the first wins.
func (g *Graph) Add(n Node) {
	if old, ok := g.nodes[n.ID]; ok && (old.Loc.Known() || !n.Loc.Known()) {
		return
	}
	nn := n
	g.nodes[n.ID] = &nn
}

// Node returns the node with this ID.
func (g *Graph) Node(id string) (*Node, bool) {
	n, ok := g.nodes[id]
	return n, ok
}

// Link adds a flow. Both ends must already be nodes.
func (g *Graph) Link(from, to string, d Data, via string) error {
	if _, ok := g.nodes[from]; !ok {
		return fmt.Errorf("flow from unknown node %s", from)
	}
	if _, ok := g.nodes[to]; !ok {
		return fmt.Errorf("flow to unknown node %s", to)
	}
	g.out[from] = append(g.out[from], Edge{To: to, Data: d, Via: via})
	return nil
}

// Connect adds a flow that is a network connection from the source.
func (g *Graph) Connect(from, to string, d Data, via string) error {
	if err := g.Link(from, to, d, via); err != nil {
		return err
	}
	es := g.out[from]
	es[len(es)-1].Net = true
	return nil
}

// Out returns the flows out of a node.
func (g *Graph) Out(id string) []Edge { return g.out[id] }

// Dropped is a flow Prune removed.
type Dropped struct {
	From string
	Edge Edge
	By   []string
}

// Prune removes every network flow that block says is blocked, and
// returns them in a fixed order. block returns what blocks the flow, or
// nothing if it isn't blocked.
func (g *Graph) Prune(block func(from string, e Edge) []string) []Dropped {
	froms := make([]string, 0, len(g.out))
	for f := range g.out {
		froms = append(froms, f)
	}
	sort.Strings(froms)
	var out []Dropped
	for _, f := range froms {
		kept := g.out[f][:0]
		for _, e := range g.out[f] {
			if e.Net {
				if by := block(f, e); len(by) > 0 {
					out = append(out, Dropped{From: f, Edge: e, By: by})
					continue
				}
			}
			kept = append(kept, e)
		}
		g.out[f] = kept
	}
	return out
}

// Exit is a node outside the boundary, or one Bonded can't place, that
// data reaches.
type Exit struct {
	Node *Node
	Data Data     // every class that reaches it, by any path
	Path []string // the shortest path, one step per node
}

type state struct {
	id   string
	data Data
	path []string
}

// Walk follows every flow from starts, each holding start, and returns
// the exits. A flow carries only the classes it is labelled with, so data
// narrows along a path. The walk stops at an exit: once data has left, the
// first place it lands is what the report needs.
func (g *Graph) Walk(starts []string, start Data, inside func(region.Location) bool) []Exit {
	seen := map[string]Data{}
	exits := map[string]*Exit{}
	var queue []state
	for _, s := range starts {
		if _, ok := g.nodes[s]; ok {
			queue = append(queue, state{id: s, data: start, path: []string{s}})
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		fresh := cur.data &^ seen[cur.id]
		if fresh == 0 {
			continue
		}
		seen[cur.id] |= fresh
		n := g.nodes[cur.id]
		if !n.Loc.Known() || !inside(n.Loc) {
			if e, ok := exits[cur.id]; ok {
				e.Data |= fresh
			} else {
				exits[cur.id] = &Exit{Node: n, Data: fresh, Path: cur.path}
			}
			continue
		}
		for _, e := range g.out[cur.id] {
			d := cur.data & e.Data
			if d == 0 {
				continue
			}
			step := e.To
			if e.Via != "" {
				step = "[" + e.Via + "] " + e.To
			}
			p := append(append([]string{}, cur.path...), step)
			queue = append(queue, state{id: e.To, data: d, path: p})
		}
	}
	out := make([]Exit, 0, len(exits))
	for _, e := range exits {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node.ID < out[j].Node.ID })
	return out
}
