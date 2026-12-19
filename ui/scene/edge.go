package scene

import (
	"math"

	"github.com/lawzava/schematic/ui/camera"
)

// EdgeHitSlop is how far from its line a press still lands on an edge, in
// screen dp on each side: a fingertip's width, at any zoom (issue #112).
const EdgeHitSlop = 22.0

// EdgeAt returns the ID of the edge nearest the screen point within
// EdgeHitSlop, or "". Edges without an ID (the sample scene) or with a
// missing block are never hit. Blocks are not checked: the caller tests them
// first, so a press on a block is a press on the block.
func (s *Scene) EdgeAt(screen camera.Point) string {
	best, bestD := "", EdgeHitSlop
	for _, e := range s.Edges {
		if e.ID == "" || s.Block(e.From) == nil || s.Block(e.To) == nil {
			continue
		}
		a, b := s.EdgeEnds(e)
		d := segmentDistance(screen, s.Cam.ToScreen(a), s.Cam.ToScreen(b))
		if d <= bestD {
			best, bestD = e.ID, d
		}
	}
	return best
}

// EdgeMid returns the screen point halfway along the edge, which EdgeAt
// finds; false when a block of the edge is missing.
func (s *Scene) EdgeMid(e Edge) (camera.Point, bool) {
	if s.Block(e.From) == nil || s.Block(e.To) == nil {
		return camera.Point{}, false
	}
	a, b := s.EdgeEnds(e)
	return s.Cam.ToScreen(camera.Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2}), true
}

// Edge returns the edge with the ID and whether it is on the canvas.
func (s *Scene) Edge(id string) (Edge, bool) {
	for _, e := range s.Edges {
		if e.ID == id && id != "" {
			return e, true
		}
	}
	return Edge{}, false
}

// SelectEdge selects the edge with the ID and clears the block selection; an
// unknown ID clears the edge selection.
func (s *Scene) SelectEdge(id string) {
	if _, ok := s.Edge(id); !ok {
		s.SelectedEdge = ""
		return
	}
	s.SelectedEdge, s.Selected = id, ""
}

// segmentDistance is the distance from p to the segment a-b.
func segmentDistance(p, a, b camera.Point) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/l2))
	}
	return math.Hypot(p.X-(a.X+t*dx), p.Y-(a.Y+t*dy))
}
