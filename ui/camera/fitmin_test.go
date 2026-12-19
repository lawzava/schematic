package camera

import "testing"

func TestReadableZoomKeepsTextLegible(t *testing.T) {
	// Block text follows BlockTextLayout; edge labels LabelSize. Both keep the
	// small text floor at the zoom a fit can choose (issue #106).
	bt := BlockTextLayout(ReadableZoom, 176, 96)
	if bt.Name.Size < MinBlockNameSize || bt.Kind.Size < MinBlockSmallSize || bt.Intent.Size < MinBlockSmallSize {
		t.Errorf("block text renders at %+v", bt)
	}
	for _, z := range []float64{MinZoom, 0.3, 0.5, ReadableZoom} {
		if got := LabelSize(z); got < MinBlockSmallSize {
			t.Errorf("edge label at zoom %v renders at %.1f px", z, got)
		}
	}
	if got := LabelSize(1); got != 11 {
		t.Errorf("edge label at zoom 1 renders at %.1f px, want 11", got)
	}
	if ReadableZoom > 1 {
		t.Error("ReadableZoom must not exceed 1")
	}
}

func TestFitReadableFitsWhenContentIsSmall(t *testing.T) {
	// Same as Fit when the content fits at a readable zoom.
	got := FitReadable(0, 0, 400, 200, 800, 600, 24)
	want := Fit(0, 0, 400, 200, 800, 600, 24)
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestFitReadableNeverShrinksBelowReadable(t *testing.T) {
	// Content 1500 wide in a 390 wide view: Fit would pick about 0.24.
	c := FitReadable(0, 0, 1500, 200, 390, 844, 24)
	if c.Zoom != ReadableZoom {
		t.Fatalf("zoom = %v, want %v", c.Zoom, ReadableZoom)
	}
}

func TestFitReadableAnchorsOverflowingAxisAtContentStart(t *testing.T) {
	// Wide content overflows horizontally: its left edge sits at the margin
	// so the first block is visible. Vertically it fits, so it is centred.
	c := FitReadable(100, 50, 1500, 100, 390, 844, 24)
	left := c.ToScreen(Point{X: 100, Y: 50})
	if d := left.X - 24; d > 1e-9 || d < -1e-9 {
		t.Errorf("left edge at %v, want the margin 24", left.X)
	}
	top, bottom := c.ToScreen(Point{X: 0, Y: 50}).Y, c.ToScreen(Point{X: 0, Y: 150}).Y
	if mid := (top + bottom) / 2; mid < 421 || mid > 423 {
		t.Errorf("vertical middle at %v, want the view centre 422", mid)
	}
}

func TestFitReadableEmptyContent(t *testing.T) {
	c := FitReadable(0, 0, 0, 0, 390, 844, 24)
	if c.Zoom != 1 {
		t.Fatalf("zoom = %v", c.Zoom)
	}
}
