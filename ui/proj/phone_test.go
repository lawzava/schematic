package proj

import (
	"fmt"
	"testing"

	"github.com/lawzava/schematic/model/grid"
	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

// Issue #125: on a 390 px phone the default view of a five-block system
// showed about three blocks. The automatic grid had four columns, and four
// default blocks in a row need about 912 px at the readable zoom. The grid
// now has two columns, so every block the store places without a layout
// fits the phone's width at camera.ReadableZoom or larger: the fit shows
// whole rows, and the person pans only vertically for the rest.
func TestIssue125AutoPlacedBlocksFitAPhoneWidth(t *testing.T) {
	views := map[string]camera.Rect{
		// The free canvas of the 390x844 phone below the top bar and above
		// the prompt bar, and of a narrower 360 px phone.
		"390x844": {X0: 0, Y0: 152, X1: 390, Y1: 700},
		"360x740": {X0: 0, Y0: 152, X1: 360, Y1: 600},
	}
	const margin = 12 // canvasMargin in ui/main.go
	for _, n := range []int{2, 5, 8, 12} {
		var nodes []Node
		var layouts []Layout
		for i, r := range grid.Place(nil, n) {
			id := fmt.Sprintf("n%02d", i)
			nodes = append(nodes, node(id, "data", id))
			layouts = append(layouts, Layout{Node: id, X: r.X, Y: r.Y, W: r.W, H: r.H})
		}
		// The store's placement (stored layouts) and the canvas fallback
		// (no layouts) give the same blocks.
		for _, snap := range []Snapshot{{Nodes: nodes, Layout: layouts}, {Nodes: nodes}} {
			bs, es := Build(snap, nil)
			for name, view := range views {
				s := &scene.Scene{Cam: camera.New()}
				s.Replace(bs, es)
				s.FitViewIn(view, margin)
				if s.Cam.Zoom < camera.ReadableZoom-1e-9 {
					t.Errorf("%d blocks on %s: zoom %v below the readable floor", n, name, s.Cam.Zoom)
				}
				whole := 0
				for _, b := range s.Blocks {
					r := s.Cam.ScreenRect(camera.Rect{X0: b.X, Y0: b.Y, X1: b.X + b.W, Y1: b.Y + b.H})
					// No horizontal overflow: a vertical pan reaches every
					// block whole.
					if r.X0 < view.X0+margin-1e-6 || r.X1 > view.X1-margin+1e-6 {
						t.Errorf("%d blocks on %s: block %s spans x %v..%v, outside %v..%v", n, name, b.ID, r.X0, r.X1, view.X0+margin, view.X1-margin)
					}
					if camera.Sliver(r, view) {
						t.Errorf("%d blocks on %s: block %s is a sliver", n, name, b.ID)
					}
					if camera.Whole(r, view) {
						whole++
					}
				}
				// Two columns of whole rows fill the first screen.
				rows := int(((view.Y1-view.Y0-2*margin)/s.Cam.Zoom-grid.DefaultH)/grid.PitchY) + 1
				if want := min(n, 2*rows); whole < want {
					t.Errorf("%d blocks on %s: %d whole on the first screen, want at least %d", n, name, whole, want)
				}
			}
		}
	}
}
