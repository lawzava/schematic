package scene

import (
	"math"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
)

func pt(x, y float64) camera.Point { return camera.Point{X: x, Y: y} }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// newScene has one 100x50 block "a" at world (100,100) and nothing else.
func newScene() *Scene {
	return &Scene{
		Cam:    camera.New(),
		Blocks: []*Block{{ID: "a", X: 100, Y: 100, W: 100, H: 50}, {ID: "b", X: 400, Y: 100, W: 100, H: 50}},
	}
}

func TestHello(t *testing.T) {
	s := Hello()
	ids := map[string]bool{}
	for _, b := range s.Blocks {
		ids[b.ID] = true
	}
	for _, want := range []string{"frontend", "users", "data", "logic", "email"} {
		if !ids[want] {
			t.Errorf("hello scene lacks block %q", want)
		}
	}
	if len(s.Edges) < 4 {
		t.Errorf("hello scene has %d edges", len(s.Edges))
	}
	for _, e := range s.Edges {
		if s.Block(e.From) == nil || s.Block(e.To) == nil {
			t.Errorf("edge %v refers to a missing block", e)
		}
	}
}

func TestEdgeEndsSitOnBorders(t *testing.T) {
	s := &Scene{Blocks: []*Block{
		{ID: "a", X: 0, Y: 0, W: 100, H: 50},
		{ID: "b", X: 300, Y: 0, W: 100, H: 50},
		{ID: "c", X: 0, Y: 300, W: 100, H: 50},
	}}
	a, b := s.EdgeEnds(Edge{From: "a", To: "b"})
	if !near(a.X, 100) || !near(a.Y, 25) || !near(b.X, 300) || !near(b.Y, 25) {
		t.Fatalf("horizontal: %v -> %v", a, b)
	}
	a, b = s.EdgeEnds(Edge{From: "a", To: "c"})
	if !near(a.X, 50) || !near(a.Y, 50) || !near(b.X, 50) || !near(b.Y, 300) {
		t.Fatalf("vertical: %v -> %v", a, b)
	}
	if a, b := s.EdgeEnds(Edge{From: "a", To: "missing"}); a != b {
		t.Fatalf("missing block should give a zero edge, got %v -> %v", a, b)
	}
}

func TestDragBlock(t *testing.T) {
	s := newScene()
	s.Cam = camera.Camera{X: 10, Y: 20, Zoom: 2}
	// Block a is at screen (210,220)..(410,320).
	s.Down(1, pt(300, 250))
	s.Move(1, pt(340, 270))
	s.Up(1)
	a := s.Block("a")
	if !near(a.X, 120) || !near(a.Y, 110) { // screen delta (40,20) / zoom 2
		t.Fatalf("block at (%v,%v), want (120,110)", a.X, a.Y)
	}
	if s.Cam != (camera.Camera{X: 10, Y: 20, Zoom: 2}) {
		t.Fatalf("camera moved while dragging a block: %+v", s.Cam)
	}
}

func TestDragEmptySpacePans(t *testing.T) {
	s := newScene()
	s.Down(1, pt(600, 600))
	s.Move(1, pt(580, 630))
	s.Up(1)
	if !near(s.Cam.X, -20) || !near(s.Cam.Y, 30) {
		t.Fatalf("camera = %+v", s.Cam)
	}
	if a := s.Block("a"); a.X != 100 || a.Y != 100 {
		t.Fatal("a block moved while panning")
	}
}

func TestMoveWithoutPressDoesNothing(t *testing.T) {
	s := newScene()
	s.Move(1, pt(150, 120))
	if s.Cam != camera.New() || s.Block("a").X != 100 {
		t.Fatal("hover changed the scene")
	}
}

func TestDraggedBlockRaisesToTop(t *testing.T) {
	s := newScene()
	s.Down(1, pt(150, 120)) // block a
	s.Up(1)
	if top := s.Blocks[len(s.Blocks)-1]; top.ID != "a" {
		t.Fatalf("top block = %q, want a", top.ID)
	}
	if s.Block("a") == nil || s.Block("b") == nil {
		t.Fatal("lookup by ID broke after reordering")
	}
}

func TestHitPicksTopmost(t *testing.T) {
	s := &Scene{Cam: camera.New(), Blocks: []*Block{
		{ID: "under", X: 0, Y: 0, W: 100, H: 100},
		{ID: "over", X: 50, Y: 50, W: 100, H: 100},
	}}
	if b := s.hit(pt(75, 75)); b == nil || b.ID != "over" {
		t.Fatalf("hit = %v", b)
	}
	if b := s.hit(pt(10, 10)); b == nil || b.ID != "under" {
		t.Fatalf("hit = %v", b)
	}
	if b := s.hit(pt(500, 500)); b != nil {
		t.Fatalf("hit = %v, want nil", b)
	}
}

func TestWheelZoomsAboutCursor(t *testing.T) {
	s := newScene()
	cursor := pt(300, 200)
	before := s.Cam.ToWorld(cursor)
	s.Wheel(cursor, -240)
	if s.Cam.Zoom <= 1 {
		t.Fatalf("zoom = %v", s.Cam.Zoom)
	}
	after := s.Cam.ToWorld(cursor)
	if !near(before.X, after.X) || !near(before.Y, after.Y) {
		t.Fatalf("world point under cursor moved: %v -> %v", before, after)
	}
}

func TestPinchZoomsAboutMidpoint(t *testing.T) {
	s := newScene()
	mid := pt(300, 400) // empty space
	world := s.Cam.ToWorld(mid)
	s.Down(1, pt(250, 400))
	s.Down(2, pt(350, 400))
	s.Move(1, pt(200, 400))
	s.Move(2, pt(400, 400)) // fingers now 200 apart, from 100
	if !near(s.Cam.Zoom, 2) {
		t.Fatalf("zoom = %v, want 2", s.Cam.Zoom)
	}
	p := s.Cam.ToScreen(world)
	if !near(p.X, mid.X) || !near(p.Y, mid.Y) {
		t.Fatalf("content under the midpoint moved to %v", p)
	}
}

func TestSecondFingerCancelsBlockDrag(t *testing.T) {
	s := newScene()
	s.Down(1, pt(150, 120)) // on block a
	s.Move(1, pt(160, 120))
	s.Down(2, pt(600, 600))
	x := s.Block("a").X
	s.Move(1, pt(200, 120))
	s.Move(2, pt(650, 600))
	if s.Block("a").X != x {
		t.Fatal("block kept moving during a pinch")
	}
}

func TestOneFingerLeftAfterPinchPans(t *testing.T) {
	s := newScene()
	s.Down(1, pt(250, 400))
	s.Down(2, pt(350, 400))
	s.Up(2)
	z := s.Cam.Zoom
	x := s.Cam.X
	s.Move(1, pt(260, 400))
	if s.Cam.Zoom != z || !near(s.Cam.X, x+10) {
		t.Fatalf("camera = %+v; want pan by 10 without zoom change", s.Cam)
	}
	// And it must not grab a block even if it ends up over one.
	s.Move(1, pt(150, 120))
	if a := s.Block("a"); a.X != 100 || a.Y != 100 {
		t.Fatal("remaining finger dragged a block")
	}
}

func TestCancelResetsGesture(t *testing.T) {
	s := newScene()
	s.Down(1, pt(150, 120))
	s.Cancel()
	s.Move(1, pt(300, 300))
	if s.Block("a").X != 100 {
		t.Fatal("block moved after cancel")
	}
	// A new press works normally.
	s.Down(3, pt(600, 600))
	s.Move(3, pt(610, 600))
	if !near(s.Cam.X, 10) {
		t.Fatalf("camera = %+v", s.Cam)
	}
}

func TestThirdPointerIgnored(t *testing.T) {
	s := newScene()
	s.Down(1, pt(250, 400))
	s.Down(2, pt(350, 400))
	s.Down(3, pt(10, 10))
	s.Move(3, pt(500, 500))
	if s.Cam != camera.New() {
		t.Fatalf("third pointer changed the camera: %+v", s.Cam)
	}
}
