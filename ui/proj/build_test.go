package proj

import (
	"encoding/json"
	"math/rand"
	"testing"

	"github.com/lawzava/schematic/model/grid"
	"github.com/lawzava/schematic/ui/scene"
)

func node(id, kind, name string) Node {
	return Node{ID: id, Kind: kind, Slug: id, DisplayName: name}
}

func blockByID(bs []*scene.Block, id string) *scene.Block {
	for _, b := range bs {
		if b.ID == id {
			return b
		}
	}
	return nil
}

func overlap(a, b *scene.Block) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func TestBuildUsesStoredLayout(t *testing.T) {
	snap := Snapshot{
		Nodes:  []Node{node("n1", "data", "Orders")},
		Layout: []Layout{{Node: "n1", X: 300, Y: 120, W: 200, H: 80}},
	}
	bs, _ := Build(snap, nil)
	b := blockByID(bs, "n1")
	if b == nil || b.X != 300 || b.Y != 120 || b.W != 200 || b.H != 80 {
		t.Fatalf("block = %+v", b)
	}
	if b.Label != "Orders" || b.Kind != "data" || b.KindLabel != "Data" {
		t.Fatalf("labels = %+v", b)
	}
}

func TestBuildLayoutWithoutSizeUsesDefaultSize(t *testing.T) {
	snap := Snapshot{Nodes: []Node{node("n1", "data", "")}, Layout: []Layout{{Node: "n1", X: 5, Y: 6}}}
	bs, _ := Build(snap, nil)
	b := bs[0]
	if b.W != DefaultW || b.H != DefaultH || b.X != 5 || b.Y != 6 {
		t.Fatalf("block = %+v", b)
	}
	if b.Label != "n1" { // falls back to the slug
		t.Fatalf("label = %q", b.Label)
	}
}

func TestAutoPlaceIsDeterministicAndNonOverlapping(t *testing.T) {
	var nodes []Node
	for _, id := range []string{"n5", "n1", "n3", "n2", "n4", "n6", "n7"} {
		nodes = append(nodes, node(id, "logic", id))
	}
	// n3 has a stored layout in the middle of the first grid cell.
	snap := Snapshot{Nodes: nodes, Layout: []Layout{{Node: "n3", X: 40, Y: 40, W: 176, H: 96}}}
	first, _ := Build(snap, nil)

	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 5; i++ {
		shuffled := snap
		shuffled.Nodes = append([]Node(nil), nodes...)
		rng.Shuffle(len(shuffled.Nodes), func(a, b int) { shuffled.Nodes[a], shuffled.Nodes[b] = shuffled.Nodes[b], shuffled.Nodes[a] })
		again, _ := Build(shuffled, nil)
		for _, b := range first {
			o := blockByID(again, b.ID)
			if o == nil || o.X != b.X || o.Y != b.Y {
				t.Fatalf("placement of %s depends on input order: %+v vs %+v", b.ID, b, o)
			}
		}
	}
	for i, a := range first {
		for _, b := range first[i+1:] {
			if overlap(a, b) {
				t.Errorf("%s and %s overlap: %+v %+v", a.ID, b.ID, a, b)
			}
		}
	}
	if b := blockByID(first, "n3"); b.X != 40 || b.Y != 40 {
		t.Errorf("stored layout moved: %+v", b)
	}
}

func TestAutoPlaceFollowsIDOrder(t *testing.T) {
	snap := Snapshot{Nodes: []Node{node("b", "data", "B"), node("a", "data", "A")}}
	bs, _ := Build(snap, nil)
	a, b := blockByID(bs, "a"), blockByID(bs, "b")
	if a.X != grid.X0 || a.Y != grid.Y0 {
		t.Fatalf("first by ID should take the first cell, got %+v", a)
	}
	if b.X <= a.X {
		t.Fatalf("second block should be to the right of the first: %+v %+v", a, b)
	}
}

// unplacedModel is three blocks an LLM run added, with server IDs and no
// stored layout.
func unplacedModel() Snapshot {
	return Snapshot{Nodes: []Node{
		node("01M7GK3QPS1WQNKSV09X55KSJZ", "data", "Data"),
		node("01M7GK3QQ2ZTPTH1RBDXG7SN8K", "logic", "Nightly report"),
		node("01M7GK3QR3RG3049XNYEHRYF5C", "users", "Users"),
	}}
}

func positions(bs []*scene.Block) map[string][2]float64 {
	m := map[string][2]float64{}
	for _, b := range bs {
		m[b.ID] = [2]float64{b.X, b.Y}
	}
	return m
}

func samePlaces(t *testing.T, before, after []*scene.Block, skip ...string) {
	t.Helper()
	got := positions(after)
outer:
	for id, p := range positions(before) {
		for _, s := range skip {
			if id == s {
				continue outer
			}
		}
		if got[id] != p {
			t.Errorf("%s moved from %v to %v", id, p, got[id])
		}
	}
}

// Fallback grid (issue #103; the store normally places every block): a placed
// block whose ID sorts before the blocks without a layout (a palette block's
// random ID, an agent's own ID) moved every such block one grid cell on.
func TestPlacingABlockLeavesUnplacedBlocksInTheirCells(t *testing.T) {
	snap := unplacedModel()
	before, _ := Build(snap, nil)
	for _, id := range []string{"00000000000000000000000001", "7ZZZZZZZZZZZZZZZZZZZZZZZZZ"} {
		placed := snap
		placed.Nodes = append(append([]Node(nil), snap.Nodes...), node(id, "logic", "New"))
		placed.Layout = []Layout{{Node: id, X: 2000, Y: 2000, W: DefaultW, H: DefaultH}}
		after, _ := Build(placed, nil)
		samePlaces(t, before, after, id)
	}
}

// Fallback grid (issue #103): a stored layout over the cell of one block
// without a layout pushed it to the next cell, which pushed every later block
// on as well.
func TestStoredLayoutOverACellMovesOnlyThatBlock(t *testing.T) {
	snap := unplacedModel()
	before, _ := Build(snap, nil)
	first := blockByID(before, "01M7GK3QPS1WQNKSV09X55KSJZ")
	placed := snap
	placed.Nodes = append(append([]Node(nil), snap.Nodes...), node("01M7GK60RRZKHK8P8SDEJP85S9", "logic", "New"))
	placed.Layout = []Layout{{Node: "01M7GK60RRZKHK8P8SDEJP85S9", X: first.X + 16, Y: first.Y + 16, W: DefaultW, H: DefaultH}}
	after, _ := Build(placed, nil)
	samePlaces(t, before, after, first.ID, "01M7GK60RRZKHK8P8SDEJP85S9")
	for i, a := range after {
		for _, b := range after[i+1:] {
			if a.ID != "01M7GK60RRZKHK8P8SDEJP85S9" && b.ID != "01M7GK60RRZKHK8P8SDEJP85S9" && overlap(a, b) {
				t.Errorf("%s and %s overlap", a.ID, b.ID)
			}
		}
	}
	if moved := blockByID(after, first.ID); overlap(moved, blockByID(after, "01M7GK60RRZKHK8P8SDEJP85S9")) {
		t.Errorf("the covered block stayed under the placed one: %+v", moved)
	}
}

func TestBuildHidesChildNodesAndTheirEdges(t *testing.T) {
	snap := Snapshot{
		Nodes: []Node{node("l", "logic", "Logic"), {ID: "t", Parent: "l", Kind: "trigger.http", Slug: "t"}, node("d", "data", "Data")},
		Edges: []Edge{
			{ID: "e1", From: "l", FromPort: "data-api", To: "d", ToPort: "data-api"},
			{ID: "e2", From: "t", FromPort: "in", To: "l", ToPort: "out"},
			{ID: "e3", From: "l", FromPort: "data-api", To: "gone", ToPort: "data-api"},
		},
	}
	bs, es := Build(snap, nil)
	if len(bs) != 2 {
		t.Fatalf("blocks = %d", len(bs))
	}
	if len(es) != 1 || es[0].ID != "e1" {
		t.Fatalf("edges = %+v", es)
	}
}

func TestEdgeLabelAndDirection(t *testing.T) {
	snap := Snapshot{
		Nodes: []Node{node("f", "frontend", "Web"), node("d", "data", "Data")},
		Edges: []Edge{{ID: "e", From: "f", FromPort: "data-api", To: "d", ToPort: "data-api"}},
	}
	_, es := Build(snap, nil)
	// Consumer to provider, as stored, labelled with the capability.
	if len(es) != 1 || es[0].From != "f" || es[0].To != "d" || es[0].Label != "data-api" {
		t.Fatalf("edge = %+v", es)
	}
}

func TestFlowEdgesAreDrawnReversed(t *testing.T) {
	// Both ends must be on the canvas for the edge to show, so use top-level
	// nodes with flow ports to pin the direction rule itself.
	snap := Snapshot{
		Nodes: []Node{node("step", "step.map", "Map"), node("trig", "trigger.http", "Trigger")},
		Edges: []Edge{{ID: "e", From: "step", FromPort: "in", To: "trig", ToPort: "out"}},
	}
	_, es := Build(snap, nil)
	if len(es) != 1 {
		t.Fatalf("edges = %+v", es)
	}
	if es[0].From != "trig" || es[0].To != "step" {
		t.Fatalf("flow edge should run provider to consumer on screen: %+v", es[0])
	}
	if es[0].Label != "" {
		t.Fatalf("flow edges carry no capability label, got %q", es[0].Label)
	}
}

func TestPendingOverridesStoredLayout(t *testing.T) {
	snap := Snapshot{Nodes: []Node{node("n", "data", "D")}, Layout: []Layout{{Node: "n", X: 1, Y: 2, W: 100, H: 50}}}
	var p Pending
	p.Drop("n", 77, 88, 100, 50)
	bs, _ := Build(snap, &p)
	if bs[0].X != 77 || bs[0].Y != 88 {
		t.Fatalf("pending drop ignored: %+v", bs[0])
	}
}

func TestSnippet(t *testing.T) {
	if got := Snippet("  one\n\ttwo   three ", 100); got != "one two three" {
		t.Fatalf("got %q", got)
	}
	if got := Snippet("abcdefghij", 5); got != "abcd…" {
		t.Fatalf("got %q", got)
	}
	if got := Snippet("åäöåäö", 4); got != "åäö…" {
		t.Fatalf("got %q", got)
	}
	if Snippet("", 5) != "" {
		t.Fatal("empty stays empty")
	}
}

func TestKindLabel(t *testing.T) {
	cases := map[string]string{"frontend": "Frontend", "trigger.http": "HTTP trigger", "custom.thing": "Thing", "x": "X"}
	for k, want := range cases {
		if got := KindLabel(k); got != want {
			t.Errorf("KindLabel(%q) = %q, want %q", k, got, want)
		}
	}
}

func TestParseSnapshot(t *testing.T) {
	raw := `{"project":"p","name":"N","revision":4,"seq":9,
	 "nodes":[{"id":"a","kind":"data","kindVersion":1,"slug":"a","displayName":"A","intent":"store","config":{}}],
	 "edges":[{"id":"e","from":"a","fromPort":"x","to":"a","toPort":"y","config":{}}],
	 "layout":[{"node":"a","x":1,"y":2,"w":3,"h":4,"collapsed":false}],"ink":[],"notes":{}}`
	s, err := ParseSnapshot([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if s.Revision != 4 || s.Seq != 9 || s.Nodes[0].Intent != "store" || s.Layout[0].W != 3 || s.Edges[0].FromPort != "x" {
		t.Fatalf("snapshot = %+v", s)
	}
	if _, err := ParseSnapshot([]byte(`{`)); err == nil {
		t.Fatal("bad JSON should fail")
	}
	if _, err := json.Marshal(s); err != nil {
		t.Fatal(err)
	}
}
