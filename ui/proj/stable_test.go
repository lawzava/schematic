package proj

import (
	"testing"

	"github.com/lawzava/schematic/model/grid"
)

// Fallback grid (issue #103; the store normally places every block): a drop
// of this tab that the server has not confirmed keeps the dropped block's
// rank, so the other blocks without a layout stay in their cells. Placed
// blocks of any ID and stored layouts over a cell are in build_test.go.
func TestFallbackKeepsCellsWhileThisTabsDropIsPending(t *testing.T) {
	nodes := []Node{node("a", "data", "A"), node("b", "data", "B"), node("c", "data", "C")}
	before, _ := Build(Snapshot{Nodes: nodes}, nil)
	var p Pending
	p.Drop("b", 900, 900, 100, 50)
	after, _ := Build(Snapshot{Nodes: nodes}, &p)
	samePlaces(t, before, after, "b")
	if b := blockByID(after, "b"); b.X != 900 || b.Y != 900 {
		t.Fatalf("b = %+v, want the drop", b)
	}
}

// The canvas fallback and the store use one grid: blocks without a layout
// in a snapshot with none stored land where the store would place them.
func TestFallbackGridIsTheStoresGrid(t *testing.T) {
	bs, _ := Build(Snapshot{Nodes: []Node{node("a", "data", "A"), node("b", "data", "B")}}, nil)
	for i, id := range []string{"a", "b"} {
		x, y := grid.Cell(i)
		if b := blockByID(bs, id); b.X != x || b.Y != y || b.W != DefaultW || b.H != DefaultH {
			t.Errorf("%s = %+v, want cell %d at (%v,%v)", id, b, i, x, y)
		}
	}
}
