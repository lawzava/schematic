package camera

import (
	"math"
	"math/bits"
	"sort"
)

// ScreenRect maps the world rectangle r to the screen.
func (c Camera) ScreenRect(r Rect) Rect {
	a, b := c.ToScreen(Point{r.X0, r.Y0}), c.ToScreen(Point{r.X1, r.Y1})
	return Rect{X0: a.X, Y0: a.Y, X1: b.X, Y1: b.Y}
}

// wholeEps is how far, in screen px, a whole block may stick out of the view.
const wholeEps = 0.5

// Whole reports whether the screen rectangle r lies fully inside view.
func Whole(r, view Rect) bool {
	return r.X0 >= view.X0-wholeEps && r.Y0 >= view.Y0-wholeEps && r.X1 <= view.X1+wholeEps && r.Y1 <= view.Y1+wholeEps
}

// Sliver reports whether view shows some of the screen rectangle r but less
// than half of its width or height: a clipped edge that reads as noise.
func Sliver(r, view Rect) bool {
	w, h := r.X1-r.X0, r.Y1-r.Y0
	vw := math.Min(r.X1, view.X1) - math.Max(r.X0, view.X0)
	vh := math.Min(r.Y1, view.Y1) - math.Max(r.Y0, view.Y0)
	if vw <= 0 || vh <= 0 || w <= 0 || h <= 0 {
		return false
	}
	return vw < w/2 || vh < h/2
}

// fitWholeNear is how many blocks, nearest the middle of the FitIn view,
// give FitWhole its candidate positions in a model of more than fitWholeAll
// blocks. It bounds the search (review of #101): the cost is O(K*n) per axis
// plus O(K*K*n/64) for the pairs, where a scan over every block edge was
// O(n^3). A model of fitWholeAll blocks or fewer searches from every block,
// so a far cluster is not missed (review of #101, round 3).
const (
	fitWholeNear = 32
	fitWholeAll  = 64
)

// nudge moves a candidate that puts a block edge exactly on the view edge or
// at half visibility a hair to the safe side, clear of float rounding.
const nudge = 0.01

// FitWhole fits the blocks (world rectangles) into view, the free canvas on
// the screen. When they fit at ReadableZoom or larger it equals FitIn on
// their bounds. When they do not, the zoom stays at ReadableZoom and the
// camera frames as many whole blocks as it can, then the fewest slivers
// (judge finding on #101), then the fewest blocks hidden above or left of
// the view, then the position nearest FitIn's, so the top rows come first
// (issue #125). It tries the FitIn position and, for the blocks nearest its
// middle, the positions where a block edge meets the margin, where a clipped
// block just leaves the view and where it is half visible.
func FitWhole(blocks []Rect, view Rect, margin float64) Camera {
	c, _ := fitWhole(blocks, view, margin)
	return c
}

// axisSets classifies every block on one axis for one camera offset, as bit
// sets: whole on the axis, visible on it, visible but less than half, and
// wholly before the view's start (above it or left of it).
type axisSets struct{ whole, vis, thin, before []uint64 }

func classify(blocks []Rect, x bool, off, z, v0, v1 float64, words int) axisSets {
	s := axisSets{make([]uint64, words), make([]uint64, words), make([]uint64, words), make([]uint64, words)}
	for i, r := range blocks {
		a0, a1 := r.Y0, r.Y1
		if x {
			a0, a1 = r.X0, r.X1
		}
		s0, s1 := off+a0*z, off+a1*z
		w, bit := i/64, uint64(1)<<(i%64)
		if s0 >= v0-wholeEps && s1 <= v1+wholeEps {
			s.whole[w] |= bit
		}
		if seen := math.Min(s1, v1) - math.Max(s0, v0); seen > 0 && s1 > s0 {
			s.vis[w] |= bit
			if seen < (s1-s0)/2 {
				s.thin[w] |= bit
			}
		}
		if s1 <= v0 {
			s.before[w] |= bit
		}
	}
	return s
}

// fitWhole is FitWhole; work counts block classifications and bit-set words
// scored, so a test can pin the cost.
func fitWhole(blocks []Rect, view Rect, margin float64) (Camera, int) {
	if len(blocks) == 0 {
		return FitIn(Rect{}, view, margin), 0
	}
	b := blocks[0]
	for _, r := range blocks {
		b = Rect{math.Min(b.X0, r.X0), math.Min(b.Y0, r.Y0), math.Max(b.X1, r.X1), math.Max(b.Y1, r.Y1)}
	}
	c := FitIn(b, view, margin)
	if c.Zoom > ReadableZoom || view.X1 <= view.X0 || view.Y1 <= view.Y0 {
		return c, 0
	}
	z := c.Zoom

	// Every block gives candidates in a small model; in a large one, the
	// blocks nearest the middle of what FitIn shows.
	mid := c.ToWorld(Point{(view.X0 + view.X1) / 2, (view.Y0 + view.Y1) / 2})
	near := make([]int, len(blocks))
	for i := range near {
		near[i] = i
	}
	dist := func(i int) float64 {
		r := blocks[i]
		return math.Hypot((r.X0+r.X1)/2-mid.X, (r.Y0+r.Y1)/2-mid.Y)
	}
	sort.SliceStable(near, func(i, j int) bool { return dist(near[i]) < dist(near[j]) })
	if len(near) > fitWholeAll {
		near = near[:fitWholeNear]
	}
	offsets := func(first, v0, v1 float64, lo, hi func(Rect) float64) []float64 {
		out := []float64{first}
		for _, i := range near {
			a0, a1 := lo(blocks[i]), hi(blocks[i])
			h := (a0 + a1) / 2
			out = append(out,
				v0+margin-a0*z, // starts at the margin
				v1-margin-a1*z, // ends at the margin
				v1-a0*z+nudge,  // just left the view past its end
				v0-a1*z-nudge,  // just left the view before its start
				v1-h*z-nudge,   // half visible at the end
				v0-h*z+nudge,   // half visible at the start
			)
		}
		return out
	}
	xs := offsets(c.X, view.X0, view.X1, func(r Rect) float64 { return r.X0 }, func(r Rect) float64 { return r.X1 })
	ys := offsets(c.Y, view.Y0, view.Y1, func(r Rect) float64 { return r.Y0 }, func(r Rect) float64 { return r.Y1 })

	words := (len(blocks) + 63) / 64
	work := 0
	xsets := make([]axisSets, len(xs))
	for i, x := range xs {
		xsets[i] = classify(blocks, true, x, z, view.X0, view.X1, words)
		work += len(blocks)
	}
	ysets := make([]axisSets, len(ys))
	for i, y := range ys {
		ysets[i] = classify(blocks, false, y, z, view.Y0, view.Y1, words)
		work += len(blocks)
	}

	// hidden counts the blocks wholly above or left of the view: the start
	// of the content, which the person does not know to pan back to. Among
	// equal framings the one nearest the FitIn position wins: the content
	// starts at the margin on an axis that overflows (FitReadable). A block
	// cut at the end of the view is no fault there: it shows there is more
	// (issue #125; the fewest clipped blocks used to win and pushed the top
	// rows down or out of view).
	type score struct {
		whole, slivers, hidden int
		dist                   float64
	}
	better := func(a, b score) bool {
		if a.whole != b.whole {
			return a.whole > b.whole
		}
		if a.slivers != b.slivers {
			return a.slivers < b.slivers
		}
		if a.hidden != b.hidden {
			return a.hidden < b.hidden
		}
		return a.dist < b.dist
	}
	best, top := c, score{whole: -1}
	for yi, ya := range ysets {
		for xi, xa := range xsets {
			s := score{dist: math.Abs(xs[xi]-c.X) + math.Abs(ys[yi]-c.Y)}
			for w := 0; w < words; w++ {
				whole := xa.whole[w] & ya.whole[w]
				vis := xa.vis[w] & ya.vis[w]
				s.whole += bits.OnesCount64(whole)
				s.slivers += bits.OnesCount64(vis & (xa.thin[w] | ya.thin[w]) &^ whole)
				s.hidden += bits.OnesCount64(xa.before[w] | ya.before[w])
			}
			work += words
			if better(s, top) {
				best, top = Camera{X: xs[xi], Y: ys[yi], Zoom: z}, s
			}
		}
	}
	return best, work
}
