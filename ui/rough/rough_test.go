package rough

import (
	"math"
	"reflect"
	"testing"
)

func TestSeedIsFNV1a64(t *testing.T) {
	// Published FNV-1a 64-bit test vectors.
	if got := Seed(""); got != 0xcbf29ce484222325 {
		t.Fatalf("Seed(\"\") = %#x", got)
	}
	if got := Seed("a"); got != 0xaf63dc4c8601ec8c {
		t.Fatalf("Seed(\"a\") = %#x", got)
	}
}

func TestDeterministicPerSeed(t *testing.T) {
	a := Rect(Seed("frontend"), 0, 0, 150, 64)
	b := Rect(Seed("frontend"), 0, 0, 150, 64)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed produced different strokes")
	}
	c := Rect(Seed("users"), 0, 0, 150, 64)
	if reflect.DeepEqual(a, c) {
		t.Fatal("different seeds produced identical strokes")
	}
}

// distToSegment is the distance from p to segment ab.
func distToSegment(p, a, b Point) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/l2))
	}
	return math.Hypot(p.X-(a.X+t*dx), p.Y-(a.Y+t*dy))
}

func TestLineIsDoubleStrokeNearIdeal(t *testing.T) {
	a, b := Point{10, 10}, Point{210, 60}
	for _, id := range []string{"e1", "e2", "e3", "e4"} {
		strokes := Line(Seed(id), a, b)
		if len(strokes) != 2 {
			t.Fatalf("%s: %d strokes, want 2 (double stroke)", id, len(strokes))
		}
		for _, s := range strokes {
			if len(s) < 3 {
				t.Fatalf("%s: stroke has %d points", id, len(s))
			}
			for _, p := range s {
				if d := distToSegment(p, a, b); d > 8 {
					t.Fatalf("%s: point %v is %.1f from the ideal line", id, p, d)
				}
			}
			if math.Hypot(s[0].X-a.X, s[0].Y-a.Y) > 6 || math.Hypot(s[len(s)-1].X-b.X, s[len(s)-1].Y-b.Y) > 6 {
				t.Fatalf("%s: stroke ends too far from the endpoints", id)
			}
		}
		if reflect.DeepEqual(strokes[0], strokes[1]) {
			t.Fatalf("%s: both passes are identical", id)
		}
	}
}

func TestLineActuallyWobbles(t *testing.T) {
	a, b := Point{0, 0}, Point{300, 0}
	var maxDev float64
	for _, p := range Line(Seed("wobble"), a, b)[0] {
		maxDev = math.Max(maxDev, math.Abs(p.Y))
	}
	if maxDev < 0.2 {
		t.Fatalf("stroke is a straight line (max deviation %.3f)", maxDev)
	}
}

func TestRectIsClosedDoubleStroke(t *testing.T) {
	x, y, w, h := 100.0, 50.0, 150.0, 64.0
	corners := []Point{{x, y}, {x + w, y}, {x + w, y + h}, {x, y + h}, {x, y}}
	strokes := Rect(Seed("block"), x, y, w, h)
	if len(strokes) != 2 {
		t.Fatalf("%d strokes, want 2", len(strokes))
	}
	for _, s := range strokes {
		for _, p := range s {
			best := math.Inf(1)
			for i := 0; i < 4; i++ {
				best = math.Min(best, distToSegment(p, corners[i], corners[i+1]))
			}
			if best > 8 {
				t.Fatalf("point %v is %.1f from the rectangle outline", p, best)
			}
		}
		first, last := s[0], s[len(s)-1]
		if math.Hypot(first.X-last.X, first.Y-last.Y) > 12 {
			t.Fatalf("outline does not close: %v -> %v", first, last)
		}
	}
}

func TestArrowHasShaftAndHead(t *testing.T) {
	a, b := Point{0, 0}, Point{200, 0}
	strokes := Arrow(Seed("a->b"), a, b)
	if len(strokes) != 4 {
		t.Fatalf("%d strokes, want 4 (2 shaft passes + 2 barbs)", len(strokes))
	}
	for _, barb := range strokes[2:] {
		// A barb starts near the tip and points back along the shaft.
		if math.Hypot(barb[0].X-b.X, barb[0].Y-b.Y) > 6 {
			t.Fatalf("barb starts at %v, far from tip %v", barb[0], b)
		}
		end := barb[len(barb)-1]
		if end.X >= b.X-4 {
			t.Fatalf("barb end %v does not trail behind the tip", end)
		}
	}
	// Both barbs on opposite sides of the shaft.
	if e0, e1 := strokes[2][len(strokes[2])-1], strokes[3][len(strokes[3])-1]; e0.Y*e1.Y >= 0 {
		t.Fatalf("barbs on the same side: %v %v", e0, e1)
	}
}

func TestGeometryChangeIsSmooth(t *testing.T) {
	// Moving an endpoint a little moves the strokes a little: jitter must not
	// be re-rolled by geometry. Edges follow blocks while they are dragged.
	s := Seed("edge")
	p := Line(s, Point{0, 0}, Point{200, 100})[0]
	q := Line(s, Point{0, 0}, Point{200.5, 100})[0]
	if len(p) != len(q) {
		t.Skipf("sample count changed (%d vs %d)", len(p), len(q))
	}
	for i := range p {
		if math.Hypot(p[i].X-q[i].X, p[i].Y-q[i].Y) > 2 {
			t.Fatalf("point %d jumped from %v to %v", i, p[i], q[i])
		}
	}
}

func TestGolden(t *testing.T) {
	// Pins the generator: changing the algorithm changes every drawing, so it
	// must be a deliberate edit of these numbers.
	s := Rect(Seed("Frontend"), 0, 0, 150, 64)
	got := [][2]float64{}
	for _, p := range s[0][:4] {
		got = append(got, [2]float64{math.Round(p.X*100) / 100, math.Round(p.Y*100) / 100})
	}
	want := [][2]float64{{1.29, -0.19}, {6.27, -0.73}, {11.27, -0.75}, {15.95, -1.01}}
	if !reflect.DeepEqual(got, want) || len(s[0]) != 89 {
		t.Fatalf("points = %v, n = %d", got, len(s[0]))
	}
}
