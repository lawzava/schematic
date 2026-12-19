package grid

import "testing"

// A stored rectangle may be any finite size. Place must jump past it instead
// of walking every covered cell (issue #103 review, F7).
func TestPlaceJumpsPastAHugeRectangle(t *testing.T) {
	huge := Rect{X0, Y0, 2000, 1e12}
	got := Place([]Rect{huge}, 2)
	if len(got) != 2 {
		t.Fatalf("placed %d", len(got))
	}
	all := []Rect{huge}
	for _, r := range got {
		if Hits(r, all) {
			t.Fatalf("%+v hits an earlier rectangle", r)
		}
		all = append(all, r)
	}
	if got[0].X != X0 || got[1].X != X0+PitchX || got[0].Y != got[1].Y {
		t.Fatalf("want the first two cells of the first free row, got %+v", got)
	}
	if got[0].Y-PitchY >= huge.Y+huge.H+Margin {
		t.Fatalf("row %v is not the first free row", got[0].Y)
	}
}

// A rectangle that covers every row ends the search. The blocks then take
// distinct cells from the start of the grid, under that rectangle: one absurd
// layout must not block every later add or the migration.
func TestPlaceEndsWhenNoRowIsFree(t *testing.T) {
	got := Place([]Rect{{-1e300, -1e300, 2e300, 2e300}}, 3)
	if len(got) != 3 {
		t.Fatalf("placed %d", len(got))
	}
	for i, r := range got {
		if x, y := Cell(i); r.X != x || r.Y != y {
			t.Fatalf("block %d at (%v,%v), want cell %d", i, r.X, r.Y, i)
		}
	}
}

func TestPlaceFillsCellsRowByRow(t *testing.T) {
	taken := []Rect{{X0 + PitchX, Y0, DefaultW, DefaultH}} // covers cell 1
	got := Place(taken, 4)
	want := []int{0, 2, 3, 4}
	for k, i := range want {
		x, y := Cell(i)
		if got[k].X != x || got[k].Y != y {
			t.Fatalf("block %d at (%v,%v), want cell %d", k, got[k].X, got[k].Y, i)
		}
	}
}
