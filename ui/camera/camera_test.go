package camera

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func nearPt(a, b Point) bool { return near(a.X, b.X) && near(a.Y, b.Y) }

func TestRoundTrip(t *testing.T) {
	c := Camera{X: 30, Y: -12, Zoom: 2.5}
	p := Point{17, 99}
	if got := c.ToWorld(c.ToScreen(p)); !nearPt(got, p) {
		t.Fatalf("round trip = %v, want %v", got, p)
	}
}

func TestPan(t *testing.T) {
	c := New().Panned(10, -5)
	if c.X != 10 || c.Y != -5 || c.Zoom != 1 {
		t.Fatalf("camera = %+v", c)
	}
}

func TestZoomAtKeepsFocusFixed(t *testing.T) {
	c := Camera{X: 20, Y: 20, Zoom: 1}
	focus := Point{300, 200}
	before := c.ToWorld(focus)
	z := c.ZoomAt(focus, 2)
	if !near(z.Zoom, 2) {
		t.Fatalf("zoom = %v, want 2", z.Zoom)
	}
	if got := z.ToWorld(focus); !nearPt(got, before) {
		t.Fatalf("world point under cursor moved: %v -> %v", before, got)
	}
}

func TestZoomClamps(t *testing.T) {
	c := New()
	if z := c.ZoomAt(Point{}, 1e6); z.Zoom != MaxZoom {
		t.Fatalf("zoom = %v, want %v", z.Zoom, MaxZoom)
	}
	if z := c.ZoomAt(Point{}, 1e-6); z.Zoom != MinZoom {
		t.Fatalf("zoom = %v, want %v", z.Zoom, MinZoom)
	}
	// At the clamp the focus point must still hold.
	focus := Point{100, 100}
	at := Camera{X: 5, Y: 5, Zoom: MaxZoom}
	if got := at.ZoomAt(focus, 3); !nearPt(got.ToWorld(focus), at.ToWorld(focus)) {
		t.Fatalf("focus moved at clamp: %+v", got)
	}
}

func TestWheelZoomDirection(t *testing.T) {
	c := New()
	if up := c.WheelZoom(Point{}, -120); up.Zoom <= 1 {
		t.Fatalf("scrolling up (negative deltaY) should zoom in, got %v", up.Zoom)
	}
	if down := c.WheelZoom(Point{}, 120); down.Zoom >= 1 {
		t.Fatalf("scrolling down should zoom out, got %v", down.Zoom)
	}
	if same := c.WheelZoom(Point{}, 0); same.Zoom != 1 {
		t.Fatalf("zero wheel changed zoom to %v", same.Zoom)
	}
}

func TestPinchSpreadDoublesZoomAboutMidpoint(t *testing.T) {
	c := Camera{X: 40, Y: 10, Zoom: 1}
	a0, b0 := Point{100, 200}, Point{200, 200} // midpoint (150, 200), 100 apart
	a1, b1 := Point{50, 200}, Point{250, 200}  // same midpoint, 200 apart
	world := c.ToWorld(Point{150, 200})
	got := c.Pinch(a0, b0, a1, b1)
	if !near(got.Zoom, 2) {
		t.Fatalf("zoom = %v, want 2", got.Zoom)
	}
	if p := got.ToScreen(world); !nearPt(p, Point{150, 200}) {
		t.Fatalf("content under midpoint moved to %v", p)
	}
}

func TestPinchTranslationPans(t *testing.T) {
	c := New()
	a0, b0 := Point{100, 100}, Point{200, 100}
	a1, b1 := Point{130, 140}, Point{230, 140} // same distance, moved (30, 40)
	got := c.Pinch(a0, b0, a1, b1)
	if !near(got.Zoom, 1) || !near(got.X, 30) || !near(got.Y, 40) {
		t.Fatalf("camera = %+v, want pan (30,40) zoom 1", got)
	}
}

func TestPinchContentFollowsFingers(t *testing.T) {
	// The world points under both fingers stay under them (for a pure
	// similarity transform that is exactly what pinch means).
	c := Camera{X: -15, Y: 33, Zoom: 1.3}
	a0, b0 := Point{120, 80}, Point{260, 310}
	a1, b1 := a0.add(Point{25, -10}), b0.add(Point{25, -10}) // translation only
	wa, wb := c.ToWorld(a0), c.ToWorld(b0)
	got := c.Pinch(a0, b0, a1, b1)
	if !nearPt(got.ToScreen(wa), a1) || !nearPt(got.ToScreen(wb), b1) {
		t.Fatalf("content did not follow fingers: %+v", got)
	}
}

func TestFitCentresAndScales(t *testing.T) {
	// A 400x200 content box in an 800x800 view with 50 margin: zoom limited by
	// width, (800-100)/400 = 1.75 but capped at 1 (no zoom-in), so use a
	// wider box to hit the width limit.
	c := Fit(100, 100, 1400, 700, 800, 800, 50)
	if !near(c.Zoom, 0.5) {
		t.Fatalf("zoom = %v, want 0.5", c.Zoom)
	}
	tl, br := c.ToScreen(Point{100, 100}), c.ToScreen(Point{1500, 800})
	if !near(tl.X, 50) || !near(br.X, 750) {
		t.Fatalf("x extent = %v..%v", tl.X, br.X)
	}
	if !near((tl.Y+br.Y)/2, 400) {
		t.Fatalf("not vertically centred: %v..%v", tl.Y, br.Y)
	}
}

func TestFitNeverZoomsPastOneAndSurvivesEmpty(t *testing.T) {
	if c := Fit(0, 0, 10, 10, 1000, 1000, 10); c.Zoom != 1 {
		t.Fatalf("small content zoomed to %v", c.Zoom)
	}
	if c := Fit(0, 0, 0, 0, 500, 500, 10); c.Zoom != 1 || math.IsNaN(c.X) {
		t.Fatalf("empty content: %+v", c)
	}
	if c := Fit(0, 0, 5000, 5000, 100, 100, 10); c.Zoom != MinZoom {
		t.Fatalf("huge content zoom = %v, want clamp %v", c.Zoom, MinZoom)
	}
}

func TestPinchClampsAndDegenerate(t *testing.T) {
	c := New()
	if got := c.Pinch(Point{0, 0}, Point{1, 0}, Point{0, 0}, Point{1000, 0}); got.Zoom != MaxZoom {
		t.Fatalf("zoom = %v, want clamp %v", got.Zoom, MaxZoom)
	}
	// Both fingers on the same spot before the move: no scale information.
	got := c.Pinch(Point{5, 5}, Point{5, 5}, Point{0, 0}, Point{50, 0})
	if got.Zoom != 1 {
		t.Fatalf("zero start distance changed zoom to %v", got.Zoom)
	}
	if math.IsNaN(got.X) || math.IsNaN(got.Y) || math.IsInf(got.X, 0) {
		t.Fatalf("camera has NaN/Inf: %+v", got)
	}
}
