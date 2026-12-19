package rough

import (
	"reflect"
	"testing"
)

func TestCleanRectIsExact(t *testing.T) {
	s := CleanRect(10, 20, 100, 50)
	if len(s) != 1 {
		t.Fatalf("strokes = %v", s)
	}
	want := Stroke{{10, 20}, {110, 20}, {110, 70}, {10, 70}, {10, 20}}
	if !reflect.DeepEqual(s[0], want) {
		t.Fatalf("clean rect = %v", s[0])
	}
}

func TestCleanArrowIsStraightWithHead(t *testing.T) {
	s := CleanArrow(Point{0, 0}, Point{100, 0})
	if len(s) != 3 {
		t.Fatalf("want shaft and two barbs, got %d strokes", len(s))
	}
	if !reflect.DeepEqual(s[0], Stroke{{0, 0}, {100, 0}}) {
		t.Fatalf("shaft = %v", s[0])
	}
	for _, barb := range s[1:] {
		if barb[0] != (Point{100, 0}) || barb[1].X >= 100 {
			t.Fatalf("barb must start at the tip and point back: %v", barb)
		}
	}
	if len(CleanArrow(Point{1, 1}, Point{1, 1})) != 1 {
		t.Fatal("a zero-length arrow has no head")
	}
}
