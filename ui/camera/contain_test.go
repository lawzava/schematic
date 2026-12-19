package camera

import "testing"

// inside reports whether the world rect r lies in view (screen), margin clear.
func inside(c Camera, r, view Rect, margin float64) bool {
	tl := c.ToScreen(Point{r.X0, r.Y0})
	br := c.ToScreen(Point{r.X1, r.Y1})
	const eps = 1e-9
	return tl.X >= view.X0+margin-eps && tl.Y >= view.Y0+margin-eps &&
		br.X <= view.X1-margin+eps && br.Y <= view.Y1-margin+eps
}

func TestContainLeavesVisibleContentAlone(t *testing.T) {
	c := Camera{X: 10, Y: 20, Zoom: 1}
	got, ok := c.Contain(Rect{50, 100, 226, 196}, Rect{0, 64, 1440, 800}, 12, ReadableZoom)
	if !ok || got != c {
		t.Fatalf("got %+v ok=%v, want the camera unchanged", got, ok)
	}
}

func TestContainPansAtTheSameZoomWhenTheContentFits(t *testing.T) {
	c := Camera{X: 0, Y: 0, Zoom: 1}
	r := Rect{1500, 100, 1676, 196} // right of a 1440 wide view
	view := Rect{97, 64, 1440, 808}
	got, ok := c.Contain(r, view, 12, ReadableZoom)
	if !ok || got.Zoom != 1 || !inside(got, r, view, 12) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	if got.Y != c.Y {
		t.Fatalf("panned vertically for content that was in range: %+v", got)
	}
}

// Issue #72: two blocks side by side are 480 dp wide; on a 390 wide phone the
// camera zooms out so both are in view.
func TestContainZoomsOutToShowWideContent(t *testing.T) {
	c := Camera{X: 0, Y: 0, Zoom: 1}
	r := Rect{40, 40, 520, 136}
	view := Rect{0, 152, 390, 700}
	got, ok := c.Contain(r, view, 12, ReadableZoom)
	if !ok || got.Zoom >= 1 || got.Zoom < ReadableZoom || !inside(got, r, view, 12) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestContainNeverZoomsIn(t *testing.T) {
	c := Camera{X: 0, Y: 0, Zoom: 0.8}
	r := Rect{3000, 40, 3010, 50}
	got, ok := c.Contain(r, Rect{0, 0, 800, 600}, 12, ReadableZoom)
	if !ok || got.Zoom != 0.8 {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestContainRefusesBelowTheFloor(t *testing.T) {
	c := Camera{X: 5, Y: 6, Zoom: 1}
	got, ok := c.Contain(Rect{0, 0, 3000, 100}, Rect{0, 0, 390, 600}, 12, ReadableZoom)
	if ok || got != c {
		t.Fatalf("got %+v ok=%v, want unchanged and not ok", got, ok)
	}
	if _, ok := c.Contain(Rect{0, 0, 10, 10}, Rect{}, 12, ReadableZoom); ok {
		t.Fatal("contained in an empty view")
	}
}

func TestFitInPlacesContentInsideTheView(t *testing.T) {
	r := Rect{40, 40, 520, 136}
	view := Rect{0, 152, 390, 700}
	c := FitIn(r, view, 12)
	if !inside(c, r, view, 12) {
		t.Fatalf("camera %+v leaves the content outside %+v", c, view)
	}
	// Content that fits at zoom 1 keeps zoom 1 and is centred in the view.
	small := Rect{0, 0, 176, 96}
	desk := Rect{97, 64, 1440, 808}
	c = FitIn(small, desk, 12)
	mid := c.ToScreen(Point{88, 48})
	if c.Zoom != 1 || mid.X != (97+1440)/2.0 || mid.Y != (64+808)/2.0 {
		t.Fatalf("camera %+v puts the middle at %+v", c, mid)
	}
}
