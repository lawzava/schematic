// Package proj is the pure part of the canvas's link to the server: the
// snapshot wire types, the mapping from a snapshot to scene blocks and
// edges (stored layout, deterministic auto-placement, capability labels,
// flow-edge direction), the decisions about when to refetch after an event,
// pending drag overrides, and the layout change the canvas sends. It does no
// I/O and has no clock, so all of it is tested on the host; the browser code
// in ui/ only moves bytes.
package proj

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lawzava/schematic/model/grid"
	"github.com/lawzava/schematic/ui/scene"
)

// Snapshot is the part of GET /api/projects/{p}/snapshot the canvas draws.
type Snapshot struct {
	Project  string   `json:"project"`
	Name     string   `json:"name"`
	Revision int64    `json:"revision"`
	Seq      int64    `json:"seq"`
	Nodes    []Node   `json:"nodes"`
	Edges    []Edge   `json:"edges"`
	Layout   []Layout `json:"layout"`
	Ink      []Ink    `json:"ink"`
}

// Node is a block (no Parent) or an L1 node (Parent set).
type Node struct {
	ID          string `json:"id"`
	Parent      string `json:"parent,omitempty"`
	Kind        string `json:"kind"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName"`
	Intent      string `json:"intent"`
}

// Edge runs from a consumer port to a provider port.
type Edge struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	FromPort string `json:"fromPort"`
	To       string `json:"to"`
	ToPort   string `json:"toPort"`
}

// Layout is a stored position and size.
type Layout struct {
	Node string  `json:"node"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
}

// ParseSnapshot decodes a snapshot response body.
func ParseSnapshot(b []byte) (Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot: %w", err)
	}
	return s, nil
}

// Default block size, in world dp: the size the store gives a block it
// places (model/grid).
const (
	DefaultW = grid.DefaultW
	DefaultH = grid.DefaultH

	maxSnippetRunes    = 90
	snippetEllipsis    = "…"
	flowCapability     = "flow"
	invokeCapability   = "invoke"
	callPort           = "call"
	unnamedKindDisplay = "Block"
)

// Build maps a snapshot to scene content. Only top-level blocks are drawn;
// L1 nodes and their edges belong to a later view. pend, when not nil,
// overrides stored positions with drags the server has not confirmed yet.
//
// The store gives every top-level block a stored layout when it adds it
// (issue #103), so the positions come from the snapshot and every tab draws
// the same. Only a snapshot that somehow lacks a block's layout uses the grid
// below, as a fallback that keeps such a block visible: each such block has a
// home cell of the store's grid (model/grid), numbered by its rank among the
// blocks without a stored layout in ID order; one whose home cell a stored or
// pending layout covers takes the first free cell after all home cells. The
// result depends only on the snapshot, never on the order of its slices.
func Build(snap Snapshot, pend *Pending) ([]*scene.Block, []scene.Edge) {
	stored := make(map[string]Layout, len(snap.Layout))
	for _, l := range snap.Layout {
		stored[l.Node] = l
	}
	var tops []Node
	for _, n := range snap.Nodes {
		if n.Parent == "" {
			tops = append(tops, n)
		}
	}
	sort.Slice(tops, func(i, j int) bool { return tops[i].ID < tops[j].ID })

	blocks := make([]*scene.Block, 0, len(tops))
	var unplaced []*scene.Block
	rank := map[*scene.Block]int{} // among the blocks without a stored layout
	for _, n := range tops {
		b := &scene.Block{
			ID: n.ID, Label: n.DisplayName, Kind: n.Kind, KindLabel: KindLabel(n.Kind),
			Intent: Snippet(n.Intent, maxSnippetRunes), W: DefaultW, H: DefaultH,
		}
		if b.Label == "" {
			b.Label = n.Slug
		}
		if b.Label == "" {
			b.Label = n.ID
		}
		l, ok := stored[n.ID]
		if !ok {
			rank[b] = len(rank)
		}
		if g, pending := pend.Get(n.ID); pending {
			l, ok = Layout{Node: n.ID, X: g.X, Y: g.Y, W: g.W, H: g.H}, true
		}
		if ok {
			b.X, b.Y = l.X, l.Y
			if l.W > 0 {
				b.W = l.W
			}
			if l.H > 0 {
				b.H = l.H
			}
		} else {
			unplaced = append(unplaced, b)
		}
		blocks = append(blocks, b)
	}

	var taken []*scene.Block
	for _, b := range blocks {
		if !contains(unplaced, b) {
			taken = append(taken, b)
		}
	}
	// Home cells are disjoint (the pitch exceeds a default block and its
	// margin), so only stored or pending layouts can cover one.
	var covered []*scene.Block
	for _, b := range unplaced {
		toCell(b, rank[b])
		if hitsAny(b, taken) {
			covered = append(covered, b)
		}
	}
	next := len(rank)
	for _, b := range covered {
		for ; ; next++ {
			toCell(b, next)
			if !hitsAny(b, taken) {
				break
			}
		}
		taken = append(taken, b)
	}

	shown := make(map[string]bool, len(blocks))
	for _, b := range blocks {
		shown[b.ID] = true
	}
	edges := make([]scene.Edge, 0, len(snap.Edges))
	sorted := append([]Edge(nil), snap.Edges...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, e := range sorted {
		if !shown[e.From] || !shown[e.To] {
			continue
		}
		capab := Capability(e.ToPort)
		se := scene.Edge{ID: e.ID, From: e.From, To: e.To, Label: capab}
		if capab == flowCapability {
			// Stored consumer to provider; execution order is the reverse.
			se.From, se.To, se.Label = e.To, e.From, ""
		}
		edges = append(edges, se)
	}
	return blocks, edges
}

// toCell moves b to grid cell i, numbered row by row.
func toCell(b *scene.Block, i int) { b.X, b.Y = grid.Cell(i) }

func contains(list []*scene.Block, b *scene.Block) bool {
	for _, o := range list {
		if o == b {
			return true
		}
	}
	return false
}

func hitsAny(b *scene.Block, others []*scene.Block) bool {
	for _, o := range others {
		if b.X < o.X+o.W+grid.Margin && o.X < b.X+b.W+grid.Margin &&
			b.Y < o.Y+o.H+grid.Margin && o.Y < b.Y+b.H+grid.Margin {
			return true
		}
	}
	return false
}

// Capability names the capability a port carries. Block ports are named
// after their capability, except the logic consumer port "call" (invoke) and
// the flow ports of L1 nodes. The table mirrors the kind registry; a test
// compares the two.
func Capability(port string) string {
	switch port {
	case "in", "out", "true", "false":
		return flowCapability
	case callPort:
		return invokeCapability
	}
	return port
}

var kindLabels = map[string]string{
	"frontend":         "Frontend",
	"users":            "Users",
	"data":             "Data",
	"files":            "Files",
	"logic":            "Logic",
	"integration":      "Integration",
	"trigger.http":     "HTTP trigger",
	"trigger.event":    "Event trigger",
	"trigger.schedule": "Schedule trigger",
	"step.condition":   "Condition",
	"step.map":         "Map",
	"step.call":        "Call",
	"step.code":        "Go code",
	"step.respond":     "Respond",
}

// KindLabel is the display name of a kind. An unknown kind gets its last
// dotted segment, capitalised.
func KindLabel(kind string) string {
	if l, ok := kindLabels[kind]; ok {
		return l
	}
	last := kind[strings.LastIndex(kind, ".")+1:]
	if last == "" {
		return unnamedKindDisplay
	}
	r, n := utf8.DecodeRuneInString(last)
	return strings.ToUpper(string(r)) + last[n:]
}

// Snippet collapses whitespace and cuts s to at most max runes, ending with
// an ellipsis when it was cut.
func Snippet(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + snippetEllipsis
}
