package camera

import (
	"math"
	"testing"
	"time"
)

// walkBlocks is the six-block walkthrough model: two stacked blocks on the
// left, Data and two Logic blocks in the middle, a report on the right.
func walkBlocks() []Rect {
	const w, h = 176, 96
	at := func(x, y float64) Rect { return Rect{X0: x, Y0: y, X1: x + w, Y1: y + h} }
	return []Rect{at(192, 40), at(192, 40), at(733.56, -80), at(733.56, 160), at(648, 40), at(952, 40)}
}

// The free canvas of the 390x844 phone below the top bar and above the
// prompt bar.
var phoneView = Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}

// Judge finding on #101 (U11): on the phone the six blocks did not fit at
// ReadableZoom, and the fit showed one block and a 4 dp sliver of the next.
// The fit must show as many whole blocks as fit and no sliver.
func TestFitWholeShowsWholeBlocksAndNoSliver(t *testing.T) {
	blocks := walkBlocks()
	c := FitWhole(blocks, phoneView, 12)
	if c.Zoom != ReadableZoom {
		t.Fatalf("zoom = %v, want %v", c.Zoom, ReadableZoom)
	}
	whole := 0
	for i, b := range blocks {
		s := c.ScreenRect(b)
		if Sliver(s, phoneView) {
			t.Errorf("block %d is a sliver on screen: %+v in %+v", i, s, phoneView)
		}
		if Whole(s, phoneView) {
			whole++
		}
	}
	// Data and both Logic blocks fit side by side in 390 px at 0.75; the
	// stacked pair on the left counts as two.
	if whole < 3 {
		t.Fatalf("whole blocks = %d, want at least 3", whole)
	}
}

// Issue #125: ten blocks in the two columns of the automatic grid, five
// rows, on the phone. Four rows fit whole at ReadableZoom either way, and the
// fit showed rows 1 to 4: nothing was cut, but the first row, where the
// system starts, was hidden above the view with no sign of it. The fit
// starts at the top rows, and the cut row below says there is more.
func TestFitWholeStartsAtTheTopRows(t *testing.T) {
	var blocks []Rect
	for i := 0; i < 10; i++ {
		x, y := 40+float64(i%2)*272, 40+float64(i/2)*160
		blocks = append(blocks, Rect{X0: x, Y0: y, X1: x + 176, Y1: y + 96})
	}
	view := Rect{X0: 0, Y0: 154, X1: 390, Y1: 696}
	c := FitWhole(blocks, view, 12)
	if c.Zoom != ReadableZoom {
		t.Fatalf("zoom = %v, want %v", c.Zoom, ReadableZoom)
	}
	whole := 0
	for i, b := range blocks {
		s := c.ScreenRect(b)
		if Sliver(s, view) {
			t.Errorf("block %d is a sliver: %+v", i, s)
		}
		if Whole(s, view) {
			whole++
		}
		if i < 2 && !Whole(s, view) {
			t.Errorf("camera %+v: block %d of the first row is not whole: %+v", c, i, s)
		}
	}
	if whole != 8 {
		t.Errorf("camera %+v: whole blocks = %d, want 8", c, whole)
	}
	// The first row starts at the margin, not lower with empty canvas above
	// it, so the fifth row shows its top under the fourth.
	if s := c.ScreenRect(blocks[0]); math.Abs(s.Y0-(view.Y0+12)) > 1e-6 {
		t.Errorf("camera %+v: the first row starts at y %v, want %v", c, s.Y0, view.Y0+12)
	}
}

// When everything fits, FitWhole is FitIn.
func TestFitWholeEqualsFitInWhenAllFit(t *testing.T) {
	blocks := walkBlocks()
	desk := Rect{X0: 97, Y0: 64, X1: 1048, Y1: 808}
	got := FitWhole(blocks, desk, 12)
	want := FitIn(Rect{X0: 192, Y0: -80, X1: 1128, Y1: 256}, desk, 12)
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSliverAndWhole(t *testing.T) {
	view := Rect{X0: 0, Y0: 0, X1: 100, Y1: 100}
	cases := []struct {
		r             Rect
		whole, sliver bool
	}{
		{Rect{10, 10, 50, 50}, true, false},
		{Rect{96, 10, 196, 50}, false, true},  // 4 of 100 wide shows
		{Rect{40, 10, 140, 50}, false, false}, // most of it shows
		{Rect{200, 10, 300, 50}, false, false},
	}
	for _, c := range cases {
		if Whole(c.r, view) != c.whole || Sliver(c.r, view) != c.sliver {
			t.Errorf("%+v: whole=%v sliver=%v", c.r, Whole(c.r, view), Sliver(c.r, view))
		}
	}
}

// Review of #101 round 2, finding 1: the best position can lie between two
// margin-aligned block edges. Six blocks fit whole at {X:12}, but the block
// at x=500 then shows a 3 px sliver; {X:17} shows the same six and no sliver.
func TestFitWholeFindsAPositionBetweenAlignedEdges(t *testing.T) {
	const w, h = 176, 96
	at := func(x, y float64) Rect { return Rect{X0: x, Y0: y, X1: x + w, Y1: y + h} }
	var blocks []Rect
	for _, x := range []float64{0, 272} {
		for _, y := range []float64{0, 160, 320} {
			blocks = append(blocks, at(x, y))
		}
	}
	blocks = append(blocks, at(-200, 160), at(500, 160))
	view := Rect{X0: 0, Y0: 0, X1: 390, Y1: 336}
	c := FitWhole(blocks, view, 12)
	whole := 0
	for i, b := range blocks {
		s := c.ScreenRect(b)
		if Sliver(s, view) {
			t.Errorf("camera %+v: block %d is a sliver on screen: %+v", c, i, s)
		}
		if Whole(s, view) {
			whole++
		}
	}
	if whole < 6 {
		t.Errorf("camera %+v: whole blocks = %d, want 6", c, whole)
	}
}

// Review of #101 round 2, finding 2: the search was O(n^3) and runs in the
// frame loop under the scene lock. 500 dispersed blocks must fit quickly.
func TestFitWholeCostIsBounded(t *testing.T) {
	var blocks []Rect
	for i := 0; i < 500; i++ {
		x, y := float64(i%25)*997, float64(i/25)*613
		blocks = append(blocks, Rect{X0: x, Y0: y, X1: x + 176, Y1: y + 96})
	}
	view := Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}
	start := time.Now()
	_, work := fitWhole(blocks, view, 12)
	// The wall-clock bound is loose for loaded CI runners (the old scan took
	// 12 s); the counted work below is the exact bound.
	if d := time.Since(start); d > time.Second {
		t.Fatalf("500 blocks took %v, want under 1s", d)
	}
	// Each axis classifies every block for 1+6K offsets; each pair of
	// offsets scores ceil(n/64) words. The old scan did (2n+1)^2*n = 5e8.
	cands := 1 + 6*fitWholeNear
	if budget := 2*cands*len(blocks) + cands*cands*((len(blocks)+63)/64); work > budget || work > 1_000_000 {
		t.Fatalf("work = %d, want at most %d and 1e6", work, budget)
	}
	t.Logf("500 blocks: work %d in %v", work, time.Since(start))
}

// Review of #101 round 3, finding 1: a cap on the candidate blocks dropped a
// far cluster in a model under 40 blocks, so the fit showed one whole block
// where six fit. Models this size search from every block.
func TestFitWholeSearchesEveryBlockOfASmallModel(t *testing.T) {
	const w, h = 176, 96
	at := func(x, y float64) Rect { return Rect{X0: x, Y0: y, X1: x + w, Y1: y + h} }
	var blocks []Rect
	for i := 0; i < 8; i++ {
		for j := 0; j < 4; j++ {
			blocks = append(blocks, at(float64(600*i), float64(800*j)))
		}
	}
	for i := 0; i < 2; i++ {
		for j := 0; j < 3; j++ {
			blocks = append(blocks, at(float64(6000+272*i), float64(3200+160*j)))
		}
	}
	view := Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}
	c := FitWhole(blocks, view, 12)
	whole := 0
	for i, b := range blocks {
		s := c.ScreenRect(b)
		if Sliver(s, view) {
			t.Errorf("camera %+v: block %d is a sliver on screen: %+v", c, i, s)
		}
		if Whole(s, view) {
			whole++
		}
	}
	if whole < 6 {
		t.Errorf("camera %+v: whole blocks = %d, want 6", c, whole)
	}
}
