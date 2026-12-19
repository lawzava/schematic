package hook

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

// Automation finds edges through the hook: each edge's ID, ends and the
// screen point that selects it, and the selected edge (issue #112).
func TestFrameDonePublishesEdges(t *testing.T) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(New().JSON(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["edges"]) != "[]" || string(raw["selectedEdge"]) != `""` {
		t.Fatalf("initial edges %s selectedEdge %s", raw["edges"], raw["selectedEdge"])
	}
	s := &scene.Scene{Cam: camera.Camera{X: 10, Zoom: 1},
		Blocks: []*scene.Block{{ID: "a", W: 100, H: 50}, {ID: "b", X: 300, W: 100, H: 50}, {ID: "c", Y: 300, W: 100, H: 50}},
		Edges:  []scene.Edge{{ID: "ab", From: "a", To: "b"}, {From: "a", To: "c"}, {ID: "gone", From: "a", To: "x"}}}
	s.SelectEdge("ab")
	h := New()
	h.FrameDone(1, s)
	snap := h.Snapshot()
	if len(snap.Edges) != 1 {
		t.Fatalf("edges %+v: only edges with an ID and both blocks", snap.Edges)
	}
	e := snap.Edges[0]
	if e.ID != "ab" || e.From != "a" || e.To != "b" || e.X != 210 || e.Y != 25 {
		t.Fatalf("edge %+v, want ab at screen (210,25)", e)
	}
	if snap.SelectedEdge != "ab" {
		t.Fatalf("selectedEdge %q", snap.SelectedEdge)
	}
}
