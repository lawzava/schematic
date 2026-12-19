package camera

import (
	"math"
	"testing"
)

// Issue #106: text on a block stays legible at any zoom a fit can choose.
// The default block is 176 by 96 dp.
func TestBlockTextLayout(t *testing.T) {
	const w, h = 176.0, 96.0
	type line struct{ size, top float64 }
	for _, c := range []struct {
		zoom              float64
		kind, name        line // size 0: not drawn
		intent            line
		intentLines       int
		nameAloneCentered bool
	}{
		// Zoom 1 and above: the sizes and places of before, scaled.
		{zoom: 1, kind: line{11, 9}, name: line{15, 31}, intent: line{11, 56}, intentLines: 2},
		{zoom: 2, kind: line{22, 18}, name: line{30, 62}, intent: line{22, 112}, intentLines: 2},
		// The phone fit: the small lines stay at the floor and the rows close up
		// so both intent lines still fit.
		{zoom: 0.75, kind: line{11, 6.75}, name: line{12, 21.45}, intent: line{11, 37.35}, intentLines: 2},
		// No room for the intent at the floor size: it goes first.
		{zoom: 0.5, kind: line{11, 4.5}, name: line{12, 18.7}},
		// No room for the kind label either: the name stays, centred.
		{zoom: 0.3, name: line{12, 7.2}, nameAloneCentered: true},
	} {
		got := BlockTextLayout(c.zoom, w, h)
		check := func(what string, l TextLine, want line, lines int) {
			t.Helper()
			if math.Abs(l.Size-want.size) > 1e-9 || (want.size > 0 && math.Abs(l.Top-want.top) > 1e-9) || l.Lines != lines {
				t.Errorf("zoom %v %s = %+v, want size %v top %v lines %d", c.zoom, what, l, want.size, want.top, lines)
			}
		}
		kindLines, intentLines := 0, c.intentLines
		if c.kind.size > 0 {
			kindLines = 1
		}
		check("kind", got.Kind, c.kind, kindLines)
		check("name", got.Name, c.name, 1)
		check("intent", got.Intent, c.intent, intentLines)
		if c.nameAloneCentered && math.Abs(got.Name.Top+got.Name.Height/2-h*c.zoom/2) > 1e-9 {
			t.Errorf("zoom %v: name alone is not centred: %+v", c.zoom, got.Name)
		}
	}
}

// The floors hold at every zoom a fit or the user can choose, no line leaves
// the block, lines do not overlap, and no text is larger than its normal size
// at that zoom.
func TestBlockTextLayoutInvariants(t *testing.T) {
	const w, h = 176.0, 96.0
	for z := MinZoom; z <= MaxZoom; z += 0.01 {
		got := BlockTextLayout(z, w, h)
		if got.Name.Size < MinBlockNameSize || got.Name.Size > math.Max(BlockNameSize*z, MinBlockNameSize) {
			t.Fatalf("zoom %.2f: name size %v", z, got.Name.Size)
		}
		prevEnd := 0.0
		for _, l := range []TextLine{got.Kind, got.Name, got.Intent} {
			if l.Lines == 0 {
				continue
			}
			if l.Size < MinBlockSmallSize-1e-9 && l != got.Name {
				t.Fatalf("zoom %.2f: line below the floor: %+v", z, l)
			}
			if l.Top < prevEnd-1e-9 || l.Top+l.Height > h*z+1e-9 {
				t.Fatalf("zoom %.2f: line overlaps or leaves the block: %+v in %+v", z, l, got)
			}
			if math.Abs(l.Height-float64(l.Lines)*LineHeight*l.Size) > 1e-9 {
				t.Fatalf("zoom %.2f: height %+v", z, l)
			}
			prevEnd = l.Top + l.Height
		}
		if got.Kind.Lines > 0 && got.Kind.Size > math.Max(BlockSmallSize*z, MinBlockSmallSize) {
			t.Fatalf("zoom %.2f: kind grew: %+v", z, got.Kind)
		}
		// The intent goes before the kind label.
		if got.Intent.Lines > 0 && got.Kind.Lines == 0 {
			t.Fatalf("zoom %.2f: intent kept without the kind label", z)
		}
	}
}

// At zoom 1 and above the rows never close up, whatever the block height: the
// text sits where it always did (name at 31 dp, intent at 56 dp).
func TestBlockTextLayoutKeepsWorldRowsAtZoomOneAndAbove(t *testing.T) {
	for _, z := range []float64{1, 2} {
		for _, h := range []float64{80, 96, 140} {
			got := BlockTextLayout(z, 176, h)
			if got.Name.Top != 31*z {
				t.Fatalf("zoom %v height %v: name top %v, want %v", z, h, got.Name.Top, 31*z)
			}
			if got.Intent.Lines > 0 && got.Intent.Top != 56*z {
				t.Fatalf("zoom %v height %v: intent top %v, want %v", z, h, got.Intent.Top, 56*z)
			}
		}
	}
}
