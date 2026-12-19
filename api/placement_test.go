package api

import (
	"testing"

	"github.com/lawzava/schematic/model/grid"
)

// Issue #103: the store places a block added without a layout, so the
// snapshot every tab fetches already carries its position.
func TestSnapshotAfterNodeAddIncludesItsLayout(t *testing.T) {
	e := newEnv(t)
	a := e.addNode("a")
	b := e.addNode("b")
	var snap struct {
		Layout []struct {
			Node string  `json:"node"`
			X    float64 `json:"x"`
			Y    float64 `json:"y"`
			W    float64 `json:"w"`
			H    float64 `json:"h"`
		} `json:"layout"`
	}
	if c := e.get("/snapshot", &snap); c != 200 {
		t.Fatalf("snapshot status %d", c)
	}
	got := map[string][4]float64{}
	for _, l := range snap.Layout {
		got[l.Node] = [4]float64{l.X, l.Y, l.W, l.H}
	}
	x0, y0 := grid.Cell(0)
	x1, y1 := grid.Cell(1)
	first, second := a, b
	if b < a {
		first, second = b, a
	}
	if len(got) != 2 || got[first] != [4]float64{x0, y0, grid.DefaultW, grid.DefaultH} || got[second] != [4]float64{x1, y1, grid.DefaultW, grid.DefaultH} {
		t.Fatalf("layout = %+v", snap.Layout)
	}
}
