package scene

import (
	"cmp"
	"math"
	"slices"
	"sort"

	"github.com/lawzava/schematic/ui/camera"
)

// placeGap is how far a new block keeps from the others, in world dp.
const placeGap = 16.0

// placeStep is the spacing of the candidate spots FreeSpot tries, in dp.
const placeStep = 24.0

// placeRings is how many rings of candidates FreeSpot tries around the centre
// before it gives up and returns the centre spot.
const placeRings = 40

// placeEdgeGap is how far a new block keeps from an arrow, in world dp: the
// label plate on the arrow extends about this far to its sides.
const placeEdgeGap = 40.0

// placeEdgeRings bounds the search for a spot clear of arrows: beyond it, a
// spot near the centre that only avoids blocks is better than a far one.
const placeEdgeRings = 12

// FreeSpot returns the top left of a w by h block as close to the world
// point centre as possible without coming within placeGap of a block, and,
// when such a spot exists within placeEdgeRings steps, within placeEdgeGap of
// an arrow (and so its label, issue #126). On an empty canvas the block is
// centred on centre. If no spot within placeRings steps is free, it returns
// the centred spot.
func (s *Scene) FreeSpot(centre camera.Point, w, h float64) (x, y float64) {
	return s.FreeSpotIn(centre, w, h, camera.Rect{})
}

// FreeSpotIn is FreeSpot for a view that shows the world rectangle visible:
// it prefers a spot whose block lies inside the visible width, so on a
// phone a new block does not land beside the columns, half off the screen
// (issue #125); a vertical pan shows it when it lies below. Only when no
// such spot is free does it take one outside. A visible rectangle narrower
// than the block constrains nothing.
func (s *Scene) FreeSpotIn(centre camera.Point, w, h float64, visible camera.Rect) (x, y float64) {
	x0, y0 := centre.X-w/2, centre.Y-h/2
	type spot struct{ x, y, d float64 }
	var spots []spot
	for i := -placeRings; i <= placeRings; i++ {
		for j := -placeRings; j <= placeRings; j++ {
			dx, dy := float64(i)*placeStep, float64(j)*placeStep
			spots = append(spots, spot{x0 + dx, y0 + dy, math.Hypot(dx, dy)})
		}
	}
	// Nearest first; ties go right, then down, so the result is stable.
	sort.SliceStable(spots, func(a, b int) bool {
		if spots[a].d != spots[b].d {
			return spots[a].d < spots[b].d
		}
		if spots[a].y != spots[b].y {
			return spots[a].y < spots[b].y
		}
		return spots[a].x > spots[b].x
	})
	inWidth := func(x float64) bool { return true }
	if visible.X1-visible.X0 >= w {
		inWidth = func(x float64) bool { return x >= visible.X0 && x+w <= visible.X1 }
	}
	// Inside the visible width first, then anywhere; in each, clear of
	// arrows near the centre first, then clear of blocks only.
	for _, inside := range []bool{true, false} {
		for _, p := range spots {
			if p.d > placeEdgeRings*placeStep {
				break
			}
			if (!inside || inWidth(p.x)) && !s.blocked(p.x, p.y, w, h, placeGap) && !s.onEdge(p.x, p.y, w, h, placeEdgeGap) {
				return p.x, p.y
			}
		}
		for _, p := range spots {
			if (!inside || inWidth(p.x)) && !s.blocked(p.x, p.y, w, h, placeGap) {
				return p.x, p.y
			}
		}
	}
	return x0, y0
}

// onEdge reports whether the rectangle comes within gap of an arrow.
func (s *Scene) onEdge(x, y, w, h, gap float64) bool {
	r := camera.Rect{X0: x, Y0: y, X1: x + w, Y1: y + h}
	for _, e := range s.Edges {
		if s.Block(e.From) == nil || s.Block(e.To) == nil {
			continue
		}
		a, b := s.EdgeEnds(e)
		if segmentRectDistance(a, b, r) < gap {
			return true
		}
	}
	return false
}

// segmentRectDistance is the distance between the segment a-b and the
// rectangle r: 0 when they touch.
func segmentRectDistance(a, b camera.Point, r camera.Rect) float64 {
	inside := func(p camera.Point) bool { return p.X >= r.X0 && p.X <= r.X1 && p.Y >= r.Y0 && p.Y <= r.Y1 }
	if inside(a) || inside(b) {
		return 0
	}
	corners := []camera.Point{{X: r.X0, Y: r.Y0}, {X: r.X1, Y: r.Y0}, {X: r.X1, Y: r.Y1}, {X: r.X0, Y: r.Y1}}
	d := math.Inf(1)
	for i, c := range corners {
		n := corners[(i+1)%4]
		if segmentsCross(a, b, c, n) {
			return 0
		}
		d = min(d, segmentDistance(c, a, b), segmentDistance(a, c, n), segmentDistance(b, c, n))
	}
	return d
}

// segmentsCross reports whether the segments p1-p2 and q1-q2 intersect.
func segmentsCross(p1, p2, q1, q2 camera.Point) bool {
	cross := func(o, a, b camera.Point) float64 { return (a.X-o.X)*(b.Y-o.Y) - (a.Y-o.Y)*(b.X-o.X) }
	d1, d2 := cross(q1, q2, p1), cross(q1, q2, p2)
	d3, d4 := cross(p1, p2, q1), cross(p1, p2, q2)
	return (d1 > 0) != (d2 > 0) && (d3 > 0) != (d4 > 0)
}

// blocked reports whether the rectangle comes within gap of any block.
func (s *Scene) blocked(x, y, w, h, gap float64) bool {
	for _, b := range s.Blocks {
		if x < b.X+b.W+gap && b.X < x+w+gap && y < b.Y+b.H+gap && b.Y < y+h+gap {
			return true
		}
	}
	return false
}

// labelSpots are the places along an arrow, as fractions from its start,
// where LabelSpot tries the label: the middle first, then outwards.
var labelSpots = []float64{0.5, 0.4, 0.6, 0.3, 0.7, 0.2, 0.8, 0.1, 0.9}

// LabelSpot returns the world centre of an edge's label plate, w by h world
// dp: the middle of the arrow, or the spot nearest to it along the arrow
// where the plate covers no block and none of the taken plates (labels
// placed before it, issue #117). When every spot covers a block, a spot clear
// of the taken plates wins (labels draw over blocks, but a plate over another
// label hides it); failing that, the first spot clear of blocks, else the
// middle. Invalid markers sit beside the arrow so even a short red
// segment stays visible.
func (s *Scene) LabelSpot(e Edge, w, h float64, taken ...camera.Rect) camera.Point {
	a, b := s.EdgeEnds(e)
	at := func(t float64) camera.Point {
		return camera.Point{X: a.X + (b.X-a.X)*t, Y: a.Y + (b.Y-a.Y)*t}
	}
	// Edges between the same blocks put their labels at different places
	// along their lines (0.2, 0.5, 0.8 for three), so the plates do not cover
	// each other whichever way the blocks lie (review of #112).
	mid := 0.5
	if k, n := s.parallel(e); n > 1 {
		mid += (float64(k) - float64(n-1)/2) * min(0.3, 0.6/float64(n-1))
		if e.To < e.From {
			mid = 1 - mid // measured from the same block as the others
		}
	}
	free := func(p camera.Point) bool {
		for _, r := range taken {
			if p.X-w/2 < r.X1 && r.X0 < p.X+w/2 && p.Y-h/2 < r.Y1 && r.Y0 < p.Y+h/2 {
				return false
			}
		}
		return true
	}
	if e.Invalid {
		center := at(0.5)
		vertical := math.Abs(b.Y-a.Y) > math.Abs(b.X-a.X)
		for offset := 6.0; offset <= 192; offset += 8 {
			for _, side := range []float64{-1, 1} {
				p := center
				if vertical {
					p.X += side * (w/2 + offset)
				} else {
					p.Y += side * (h/2 + offset)
				}
				if free(p) && !s.blocked(p.X-w/2, p.Y-h/2, w, h, 4) {
					return p
				}
			}
		}
	}
	var clearOfLabels, clearOfBlocks *camera.Point
	for _, t := range labelSpots {
		t := mid + t - 0.5
		if t <= 0.05 || t >= 0.95 {
			continue
		}
		p := at(t)
		onBlock, onLabel := s.blocked(p.X-w/2, p.Y-h/2, w, h, 0), !free(p)
		switch {
		case !onBlock && !onLabel:
			return p
		case !onLabel && clearOfLabels == nil:
			clearOfLabels = &p
		case !onBlock && clearOfBlocks == nil:
			clearOfBlocks = &p
		}
	}
	switch {
	case clearOfLabels != nil:
		return *clearOfLabels
	case clearOfBlocks != nil:
		return *clearOfBlocks
	}
	return at(mid)
}

// LabelOrder is the edges in the order their labels are placed: shortest
// arrow first, since a short arrow has the fewest spots along it.
func (s *Scene) LabelOrder() []Edge {
	out := slices.Clone(s.Edges)
	length := func(e Edge) float64 {
		a, b := s.EdgeEnds(e)
		return math.Hypot(b.X-a.X, b.Y-a.Y)
	}
	slices.SortStableFunc(out, func(a, b Edge) int { return cmp.Compare(length(a), length(b)) })
	return out
}

// Show moves the camera so that the blocks with the IDs come into view
// (screen dp), margin clear of its edges: it pans if they fit at the current
// zoom and otherwise zooms out, down to camera.ReadableZoom. When they do not
// fit even then, it pans the first of them into view. It reports whether the
// camera moved. Unknown IDs are ignored.
func (s *Scene) Show(ids []string, view camera.Rect, margin float64) bool {
	var r camera.Rect
	var first *Block
	for _, id := range ids {
		b := s.Block(id)
		if b == nil {
			continue
		}
		if first == nil {
			first = b
			r = camera.Rect{X0: b.X, Y0: b.Y, X1: b.X + b.W, Y1: b.Y + b.H}
			continue
		}
		r.X0, r.Y0 = min(r.X0, b.X), min(r.Y0, b.Y)
		r.X1, r.Y1 = max(r.X1, b.X+b.W), max(r.Y1, b.Y+b.H)
	}
	if first == nil {
		return false
	}
	c, ok := s.Cam.Contain(r, view, margin, camera.ReadableZoom)
	if !ok {
		c = s.Cam.Reveal(camera.Point{X: first.X, Y: first.Y}, camera.Point{X: first.W, Y: first.H}, view, margin)
	}
	moved := c != s.Cam
	s.Cam = c
	return moved
}

// FitViewIn sets the camera so all blocks fit in the screen rectangle view
// (the canvas the chrome leaves free), margin clear of its edges, centred. It
// never zooms in past 1 or out past camera.ReadableZoom; when the blocks do
// not fit at that zoom it frames as many whole blocks as fit (camera.FitWhole).
func (s *Scene) FitViewIn(view camera.Rect, margin float64) {
	rs := make([]camera.Rect, len(s.Blocks))
	for i, b := range s.Blocks {
		rs[i] = camera.Rect{X0: b.X, Y0: b.Y, X1: b.X + b.W, Y1: b.Y + b.H}
	}
	s.Cam = camera.FitWhole(rs, view, margin)
}

// Idle reports whether no pointer is down: no drag, pan or pinch is going on.
func (s *Scene) Idle() bool { return len(s.ptrs) == 0 }
