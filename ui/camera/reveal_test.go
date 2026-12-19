package camera

import "testing"

func TestRevealLeavesAVisibleBlockAlone(t *testing.T) {
	c := Camera{X: 0, Y: 0, Zoom: 1}
	view := Rect{X0: 0, Y0: 0, X1: 390, Y1: 400}
	if got := c.Reveal(Point{50, 100}, Point{176, 96}, view, 8); got != c {
		t.Fatalf("moved a visible block: %+v", got)
	}
}

// On a phone the bottom sheet covers the lower part of the canvas; a block
// behind it is panned up into the area above.
func TestRevealPansABlockOutOfTheSheet(t *testing.T) {
	c := Camera{X: 40, Y: 500, Zoom: 1} // block at screen y 500..596
	view := Rect{X0: 0, Y0: 72, X1: 390, Y1: 360}
	got := c.Reveal(Point{0, 0}, Point{176, 96}, view, 8)
	sy := got.ToScreen(Point{0, 96}).Y
	if sy > view.Y1-8+1e-9 {
		t.Fatalf("block bottom at %.1f, below the area", sy)
	}
	if got.X != c.X {
		t.Fatalf("panned sideways: %+v", got)
	}
	if got.Zoom != 1 {
		t.Fatalf("zoom changed: %+v", got)
	}
}

func TestRevealPansFromAboveAndTheSide(t *testing.T) {
	c := Camera{X: -300, Y: 10, Zoom: 1}
	view := Rect{X0: 0, Y0: 72, X1: 390, Y1: 360}
	got := c.Reveal(Point{0, 0}, Point{176, 96}, view, 8)
	tl := got.ToScreen(Point{0, 0})
	br := got.ToScreen(Point{176, 96})
	if tl.X < 8-1e-9 || tl.Y < 72+8-1e-9 || br.X > 390-8+1e-9 || br.Y > 360-8+1e-9 {
		t.Fatalf("block at %+v..%+v is outside the area", tl, br)
	}
}

// A block bigger than the area is aligned to its top left.
func TestRevealAlignsABlockThatDoesNotFit(t *testing.T) {
	c := Camera{X: 500, Y: 500, Zoom: 2}
	view := Rect{X0: 0, Y0: 72, X1: 200, Y1: 200}
	got := c.Reveal(Point{0, 0}, Point{400, 300}, view, 8)
	tl := got.ToScreen(Point{0, 0})
	if tl.X != 8 || tl.Y != 72+8 {
		t.Fatalf("top left = %+v", tl)
	}
}

func TestRevealIgnoresAnEmptyArea(t *testing.T) {
	c := Camera{X: 1, Y: 2, Zoom: 1}
	if got := c.Reveal(Point{0, 0}, Point{10, 10}, Rect{}, 8); got != c {
		t.Fatalf("got %+v", got)
	}
}
