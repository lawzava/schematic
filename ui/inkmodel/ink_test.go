package inkmodel

import (
	"math"
	"reflect"
	"testing"
)

func TestSimplifyKeepsCornersEndpointsAndPressure(t *testing.T) {
	points := []Point{{X: 0, Pressure: .5}, {X: 1, Y: .1, Pressure: .5}, {X: 2, Pressure: .5}, {X: 2, Y: 2, Pressure: .5}, {X: 2, Y: 3, Pressure: .5}}
	want := []Point{points[0], points[2], points[4]}
	if got := Simplify(points, .2); !reflect.DeepEqual(got, want) {
		t.Fatalf("simplify = %+v, want %+v", got, want)
	}
	if points[1].Y != .1 {
		t.Fatal("input mutated")
	}
	pressure := []Point{{Pressure: .1}, {X: 1, Pressure: 1, TiltX: 40}, {X: 2, Pressure: .1}}
	if got := Simplify(pressure, 1); len(got) != 3 || got[1].TiltX != 40 {
		t.Fatalf("pressure peak lost: %+v", got)
	}
	for _, p := range [][]Point{nil, {{X: 2}}, {{X: 2}, {X: 2}}, {{X: 0}, {X: 1}, {X: 0}}} {
		if got := Simplify(p, .1); len(got) == 0 && len(p) > 0 {
			t.Fatal("lost short stroke")
		}
	}
}

func TestHitUsesSweptEraserAndPressureWidth(t *testing.T) {
	s := Stroke{Points: []Point{{X: 0, Y: 0, Pressure: 1}, {X: 10, Y: 0, Pressure: 1}}}
	if !Hit(s, Point{X: 5, Y: -20}, Point{X: 5, Y: 20}, 1) {
		t.Fatal("fast eraser crossing missed")
	}
	if Hit(s, Point{X: 15, Y: -20}, Point{X: 15, Y: 20}, 1) {
		t.Fatal("remote eraser hit")
	}
	if !Hit(s, Point{X: 5, Y: 2}, Point{X: 5, Y: 2}, .5) {
		t.Fatal("pressure width missed")
	}
	if Hit(Stroke{}, Point{}, Point{}, 1) {
		t.Fatal("empty ink hit")
	}
	if !Hit(Stroke{Points: []Point{{X: 4, Y: 4, Pressure: .5}}}, Point{X: 4, Y: 4}, Point{X: 4, Y: 4}, 0) {
		t.Fatal("dot missed")
	}
	if Width(1) <= Width(.1) || math.IsNaN(Width(math.NaN())) {
		t.Fatal("invalid pressure width")
	}
}

func TestPointerRoutingPalmAndTools(t *testing.T) {
	var r Router
	if got := r.Down(1, "touch", 1, false, false); got != Gesture {
		t.Fatal(got)
	}
	if got := r.Down(2, "pen", 1, false, false); got != Draw {
		t.Fatal(got)
	}
	if got := r.Down(3, "touch", 1, true, true); got != Ignore {
		t.Fatal("palm accepted", got)
	}
	r.Up(2)
	if got := r.Route(3); got != Ignore {
		t.Fatal("palm accepted after pen up", got)
	}
	if got := r.Route(1); got != Ignore {
		t.Fatal("preexisting palm still gestures", got)
	}
	r.Up(3)
	if got := r.Down(3, "touch", 1, true, true); got != Erase {
		t.Fatal("a lone finger must use the ink tool beside a rejected palm", got)
	}
	r.Up(3)
	if got := r.Down(4, "mouse", 1, false, false); got != Gesture {
		t.Fatal(got)
	}
	r.Up(4)
	if got := r.Down(4, "mouse", 1, true, false); got != Draw {
		t.Fatal(got)
	}
	r.Up(4)
	if got := r.Down(4, "mouse", 1, false, true); got != Erase {
		t.Fatal(got)
	}
	if got := r.Down(5, "pen", 32, false, false); got != Erase {
		t.Fatal("pen eraser bit", got)
	}
	r.Up(5)
	if got := r.Down(5, "pen", 2, false, false); got != Ignore {
		t.Fatal("hover/barrel is not contact", got)
	}
	r.Cancel()
	if got := r.Down(6, "touch", 1, false, false); got != Gesture {
		t.Fatal("cancel left pen contact", got)
	}
}

func TestDecodeRejectsMalformedAndSupportsOpaqueRows(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"points":[{"x":1e999}]}`, `{"points":[{"pressure":2}]}`} {
		if _, err := Decode([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	s, err := Decode([]byte(`{"points":[{"x":2,"y":3,"pressure":0.7,"tiltX":30,"tiltY":-20}]}`))
	if err != nil || len(s.Points) != 1 || s.Points[0].TiltY != -20 {
		t.Fatalf("decode=%+v %v", s, err)
	}
}

func TestAddArgsRejectsOversizedStroke(t *testing.T) {
	if _, err := AddArgs(NewID(), Stroke{Points: make([]Point, 2001)}); err == nil {
		t.Fatal("oversized stroke accepted for an unbounded request")
	}
}
