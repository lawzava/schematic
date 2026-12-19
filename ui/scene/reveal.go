package scene

import (
	"math"

	"github.com/lawzava/schematic/ui/camera"
)

// Reveal pans the camera so that the block lies inside view (screen dp), clear
// of the edges by margin. For an edge's ID it reveals the middle of the edge,
// where it is selected and labelled. It reports whether the camera moved. An
// unknown ID does nothing.
func (s *Scene) Reveal(id string, view camera.Rect, margin float64) bool {
	var at, size camera.Point
	if b := s.Block(id); b != nil {
		at, size = camera.Point{X: b.X, Y: b.Y}, camera.Point{X: b.W, Y: b.H}
	} else if e, ok := s.Edge(id); ok && s.Block(e.From) != nil && s.Block(e.To) != nil {
		// The whole edge with its arrowhead when the view holds it; else the
		// part around its middle (and label) that fits. A box that does not
		// fit would be aligned to its top and could push the middle out.
		const pad = 16.0
		a, b := s.EdgeEnds(e)
		mx, my := (a.X+b.X)/2, (a.Y+b.Y)/2
		w := min(math.Abs(b.X-a.X)+2*pad, max(0, (view.X1-view.X0-2*margin)/s.Cam.Zoom))
		h := min(math.Abs(b.Y-a.Y)+2*pad, max(0, (view.Y1-view.Y0-2*margin)/s.Cam.Zoom))
		at, size = camera.Point{X: mx - w/2, Y: my - h/2}, camera.Point{X: w, Y: h}
	} else {
		return false
	}
	c := s.Cam.Reveal(at, size, view, margin)
	moved := c != s.Cam
	s.Cam = c
	return moved
}
