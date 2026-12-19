package scene

import (
	"math"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
)

// edgeScene has blocks a (100,100)-(200,150) and b (400,100)-(500,150) joined
// by edge "ab", which runs along y = 125 from x = 200 to x = 400.
func edgeScene() *Scene {
	s := newScene()
	s.Edges = []Edge{{ID: "ab", From: "a", To: "b", Label: "data-api"}}
	return s
}

func tap(s *Scene, p camera.Point) {
	s.Down(1, p)
	s.Up(1)
}

func TestEdgeAtHasAGenerousTouchArea(t *testing.T) {
	s := edgeScene()
	for _, c := range []struct {
		p    camera.Point
		want string
	}{
		{pt(300, 125), "ab"},
		{pt(300, 125-EdgeHitSlop+0.5), "ab"},
		{pt(300, 125+EdgeHitSlop-0.5), "ab"},
		{pt(300, 125+EdgeHitSlop+1), ""},
		{pt(205, 140), "ab"}, // near the end at a's border
		{pt(380, 300), ""},
	} {
		if got := s.EdgeAt(c.p); got != c.want {
			t.Errorf("EdgeAt(%v) = %q, want %q", c.p, got, c.want)
		}
	}
}

func TestEdgeAtIsMeasuredOnScreen(t *testing.T) {
	// At zoom 0.5 the slop stays EdgeHitSlop screen dp: a finger is as wide at
	// any zoom.
	s := edgeScene()
	s.Cam = camera.Camera{Zoom: 0.5}
	// The edge is at screen y 62.5 between x 100 and 200.
	if got := s.EdgeAt(pt(150, 62.5+EdgeHitSlop-1)); got != "ab" {
		t.Fatalf("zoomed out: %q", got)
	}
	if got := s.EdgeAt(pt(150, 62.5+EdgeHitSlop+1)); got != "" {
		t.Fatalf("zoomed out, outside: %q", got)
	}
}

func TestEdgeAtPicksTheNearestEdge(t *testing.T) {
	s := edgeScene()
	s.Blocks = append(s.Blocks, &Block{ID: "c", X: 100, Y: 140, W: 100, H: 50}, &Block{ID: "d", X: 400, Y: 140, W: 100, H: 50})
	s.Edges = append(s.Edges, Edge{ID: "cd", From: "c", To: "d"}) // y = 165
	if got := s.EdgeAt(pt(300, 150)); got != "cd" {
		t.Fatalf("EdgeAt between two edges = %q, want the nearer cd", got)
	}
}

func TestEdgeAtSkipsEdgesWithoutBlocksOrID(t *testing.T) {
	s := edgeScene()
	s.Edges = append(s.Edges, Edge{ID: "gone", From: "a", To: "missing"}, Edge{From: "a", To: "b"})
	if got := s.EdgeAt(pt(0, 0)); got != "" {
		t.Fatalf("an edge with a missing block was hit: %q", got)
	}
	if got := s.EdgeAt(pt(300, 125)); got != "ab" {
		t.Fatalf("EdgeAt = %q", got)
	}
}

func TestTapOnAnEdgeSelectsIt(t *testing.T) {
	s := edgeScene()
	s.Selected = "a"
	taps := s.Taps
	tap(s, pt(300, 130))
	if s.SelectedEdge != "ab" || s.Selected != "" {
		t.Fatalf("after tapping the edge: edge %q block %q", s.SelectedEdge, s.Selected)
	}
	if s.Taps != taps+1 {
		t.Fatalf("an edge tap counts as a tap (reopens a dismissed sheet): %d", s.Taps)
	}
	// A block tap selects the block and clears the edge.
	tap(s, pt(150, 125))
	if s.SelectedEdge != "" || s.Selected != "a" {
		t.Fatalf("after tapping a block: edge %q block %q", s.SelectedEdge, s.Selected)
	}
	// A tap on empty canvas clears both.
	tap(s, pt(300, 125))
	tap(s, pt(300, 600))
	if s.SelectedEdge != "" || s.Selected != "" {
		t.Fatalf("after tapping empty canvas: edge %q block %q", s.SelectedEdge, s.Selected)
	}
}

func TestDragFromAnEdgePansAndKeepsTheSelection(t *testing.T) {
	s := edgeScene()
	s.Selected = "a"
	s.Down(1, pt(300, 125))
	s.Move(1, pt(340, 160))
	s.Up(1)
	if s.SelectedEdge != "" || s.Selected != "a" {
		t.Fatalf("a drag that began on an edge changed the selection: edge %q block %q", s.SelectedEdge, s.Selected)
	}
	if s.Cam.X != 40 || s.Cam.Y != 35 {
		t.Fatalf("the drag did not pan: %+v", s.Cam)
	}
}

func TestBlocksWinOverEdges(t *testing.T) {
	// The edge's slop reaches into block a; a tap there is a tap on the block.
	s := edgeScene()
	tap(s, pt(195, 125))
	if s.Selected != "a" || s.SelectedEdge != "" {
		t.Fatalf("block %q edge %q", s.Selected, s.SelectedEdge)
	}
}

func TestSelectEdgeAndReplace(t *testing.T) {
	s := edgeScene()
	s.Selected = "a"
	s.SelectEdge("ab")
	if s.SelectedEdge != "ab" || s.Selected != "" {
		t.Fatalf("SelectEdge: edge %q block %q", s.SelectedEdge, s.Selected)
	}
	s.Select("b")
	if s.SelectedEdge != "" || s.Selected != "b" {
		t.Fatalf("Select clears the edge: edge %q block %q", s.SelectedEdge, s.Selected)
	}
	s.SelectEdge("ab")
	s.SelectEdge("missing")
	if s.SelectedEdge != "" {
		t.Fatalf("an unknown edge ID must clear the selection, got %q", s.SelectedEdge)
	}
	s.SelectEdge("ab")
	s.Replace([]*Block{{ID: "a", X: 100, Y: 100, W: 100, H: 50}, {ID: "b", X: 400, Y: 100, W: 100, H: 50}}, s.Edges)
	if s.SelectedEdge != "ab" {
		t.Fatalf("a snapshot that keeps the edge cleared its selection")
	}
	s.Replace(s.Blocks, nil)
	if s.SelectedEdge != "" {
		t.Fatalf("a snapshot without the edge kept it selected: %q", s.SelectedEdge)
	}
}

func TestRevealAnEdgeBringsItsMiddleIntoView(t *testing.T) {
	// The edge's middle is at world (300,125); the view is the left 250 dp of
	// the screen (a sheet covers the rest), so the camera must pan left.
	s := edgeScene()
	view := camera.Rect{X0: 0, Y0: 0, X1: 250, Y1: 600}
	if !s.Reveal("ab", view, 12) {
		t.Fatal("the camera did not move")
	}
	p, _ := s.EdgeMid(s.Edges[0])
	if p.X < 12 || p.X > 250-12 || p.Y < 12 || p.Y > 600-12 {
		t.Fatalf("the edge's middle is at screen %v, outside the view", p)
	}
	if s.Reveal("missing", view, 12) {
		t.Fatal("an unknown ID moved the camera")
	}
}

// parallelScene has blocks a and b side by side (or one above the other) with
// three edges between them: two from a to b (data-api and events) and one
// back from b to a.
func parallelScene(vertical bool) *Scene {
	s := newScene()
	if vertical {
		s.Blocks[1].X, s.Blocks[1].Y = 100, 400
	}
	s.Edges = []Edge{
		{ID: "ab-data", From: "a", To: "b", Label: "data-api"},
		{ID: "ab-events", From: "a", To: "b", Label: "events"},
		{ID: "ba-invoke", From: "b", To: "a", Label: "invoke"},
	}
	return s
}

// F2: edges between the same two blocks, in either direction, are drawn
// apart, each is selected by a tap on it, and the hook midpoints differ.
func TestParallelEdgesAreDrawnApartAndEachIsSelectable(t *testing.T) {
	for _, vertical := range []bool{false, true} {
		s := parallelScene(vertical)
		var mids []camera.Point
		for _, e := range s.Edges {
			p, ok := s.EdgeMid(e)
			if !ok {
				t.Fatalf("no midpoint for %s", e.ID)
			}
			for _, q := range mids {
				if d := segmentDistance(p, q, q); d < 20 {
					t.Fatalf("vertical=%v: %s's middle is %.1f dp from another's", vertical, e.ID, d)
				}
			}
			mids = append(mids, p)
			if got := s.EdgeAt(p); got != e.ID {
				t.Errorf("vertical=%v: a tap on %s's middle selects %q", vertical, e.ID, got)
			}
			tap(s, p)
			if s.SelectedEdge != e.ID {
				t.Errorf("vertical=%v: tapping %s selected %q", vertical, e.ID, s.SelectedEdge)
			}
			// Both ends stay on the borders of their blocks.
			a, b := s.EdgeEnds(e)
			for _, end := range []struct {
				p  camera.Point
				id string
			}{{a, e.From}, {b, e.To}} {
				bl := s.Block(end.id)
				onX := near(end.p.X, bl.X) || near(end.p.X, bl.X+bl.W)
				onY := near(end.p.Y, bl.Y) || near(end.p.Y, bl.Y+bl.H)
				in := end.p.X >= bl.X-1e-9 && end.p.X <= bl.X+bl.W+1e-9 && end.p.Y >= bl.Y-1e-9 && end.p.Y <= bl.Y+bl.H+1e-9
				if !in || !(onX || onY) {
					t.Errorf("vertical=%v: %s ends at %v, not on %s's border", vertical, e.ID, end.p, end.id)
				}
			}
		}
	}
}

// The label plates of parallel edges do not overlap, whichever way the
// blocks are arranged.
func TestParallelEdgeLabelsDoNotOverlap(t *testing.T) {
	const w, h = 60.0, 16.0
	for _, vertical := range []bool{false, true} {
		s := parallelScene(vertical)
		var spots []camera.Point
		for _, e := range s.Edges {
			p := s.LabelSpot(e, w, h)
			for _, q := range spots {
				if math.Abs(p.X-q.X) < w && math.Abs(p.Y-q.Y) < h {
					t.Errorf("vertical=%v: %s's label at %v overlaps one at %v", vertical, e.ID, p, q)
				}
			}
			spots = append(spots, p)
		}
	}
}

// J1: the reveal frames the whole selected edge when the free strip holds
// it, and otherwise as much of it as fits around its middle.
func TestRevealFramesTheEdge(t *testing.T) {
	inside := func(p camera.Point, v camera.Rect) bool {
		return p.X >= v.X0 && p.X <= v.X1 && p.Y >= v.Y0 && p.Y <= v.Y1
	}
	s := edgeScene() // the edge runs 200 dp along y = 125
	s.Cam = camera.Camera{X: 300, Y: 400, Zoom: 1}
	big := camera.Rect{X0: 0, Y0: 150, X1: 390, Y1: 400}
	s.Reveal("ab", big, 12)
	a, b := s.EdgeEnds(s.Edges[0])
	if !inside(s.Cam.ToScreen(a), big) || !inside(s.Cam.ToScreen(b), big) {
		t.Fatalf("both ends fit the view but are not in it: %v %v", s.Cam.ToScreen(a), s.Cam.ToScreen(b))
	}
	small := camera.Rect{X0: 0, Y0: 150, X1: 120, Y1: 200}
	s.Reveal("ab", small, 12)
	if p, _ := s.EdgeMid(s.Edges[0]); !inside(p, small) {
		t.Fatalf("the middle %v is outside a view too small for the edge", p)
	}
}

func TestEdgeMid(t *testing.T) {
	s := edgeScene()
	s.Cam = camera.Camera{X: 10, Y: 20, Zoom: 2}
	p, ok := s.EdgeMid(s.Edges[0])
	if !ok || !near(p.X, 610) || !near(p.Y, 270) {
		t.Fatalf("EdgeMid = %v %v, want screen (610,270)", p, ok)
	}
	if s.EdgeAt(p) != "ab" {
		t.Fatalf("the published midpoint does not hit its edge")
	}
	if _, ok := s.EdgeMid(Edge{ID: "x", From: "a", To: "missing"}); ok {
		t.Fatalf("EdgeMid of an edge with a missing block")
	}
}
