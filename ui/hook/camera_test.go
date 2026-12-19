package hook

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

// Issue #72 oracle: window.__schematic reports the world rectangle the free
// canvas shows (cameraBounds) and each block's size, so a check can tell that
// every block is fully in view.
func TestCameraBoundsAreTheFreeCanvasInWorldUnits(t *testing.T) {
	h := New()
	s := &scene.Scene{Cam: camera.Camera{X: 10, Y: 100, Zoom: 0.5}}
	s.Replace([]*scene.Block{{ID: "a", X: 40, Y: 40, W: 176, H: 96}}, nil)
	h.SetCanvas(camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700})
	h.FrameDone(1, s)
	snap := h.Snapshot()
	want := Bounds{X: -20, Y: 104, W: 780, H: 1096}
	if snap.CameraBounds != want {
		t.Fatalf("cameraBounds = %+v, want %+v", snap.CameraBounds, want)
	}
	if snap.Canvas != (Bounds{X: 0, Y: 152, W: 390, H: 548}) {
		t.Fatalf("canvas = %+v", snap.Canvas)
	}
	if b := snap.Blocks[0]; b.W != 176 || b.H != 96 {
		t.Fatalf("block = %+v", b)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(h.JSON(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"cameraBounds", "canvas"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("snapshot lacks %q", k)
		}
	}
}
