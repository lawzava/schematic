// Package grid is the automatic placement grid of top-level blocks, in world
// dp (issue #103). The model store places a block it adds without a layout
// on it; the canvas uses the same numbers for its default block size and for
// its fallback when a snapshot lacks a layout. It imports nothing, so the
// WASM canvas can use it without the store.
package grid

// Default block size, the first cell's top left, the cell pitch, the number
// of columns, and the gap a placed block keeps from every other block.
//
// The grid is narrow first (issue #125), for every writer: two columns are
// 2*176+96 = 448 dp wide, which at the canvas's readable zoom (0.75) is 336
// px, so a fit leaves 12 px on each side of a 360 px phone. The 96 dp gap
// between the columns holds an edge label plate such as "data-api" (65 dp
// at that zoom), and the 64 dp gap between rows one 27 dp high. A wide
// screen shows the same stored layout; people move blocks where they want.
const (
	DefaultW, DefaultH = 176.0, 96.0
	X0, Y0             = 40.0, 40.0
	PitchX, PitchY     = 272.0, 160.0
	Cols               = 2
	Margin             = 16.0
)

// Rect is a block rectangle.
type Rect struct{ X, Y, W, H float64 }

// Cell returns the top left of cell i, numbered row by row.
func Cell(i int) (x, y float64) {
	return X0 + float64(i%Cols)*PitchX, Y0 + float64(i/Cols)*PitchY
}

// Sized returns r with the default size where its width or height is not
// positive, as the canvas draws it.
func (r Rect) Sized() Rect {
	if r.W <= 0 {
		r.W = DefaultW
	}
	if r.H <= 0 {
		r.H = DefaultH
	}
	return r
}

// Hits reports whether r comes within Margin of any of others.
func Hits(r Rect, others []Rect) bool {
	for _, o := range others {
		if r.X < o.X+o.W+Margin && o.X < r.X+r.W+Margin &&
			r.Y < o.Y+o.H+Margin && o.Y < r.Y+r.H+Margin {
			return true
		}
	}
	return false
}

// Place returns default-size rectangles for n new blocks, in order: each takes
// the first cell, row by row, that does not come within Margin of taken or of
// the blocks placed before it. A stored rectangle may be any finite size, so
// the search jumps past a blocking rectangle instead of walking the cells it
// covers: the work is bounded by the number of rectangles, not by their size.
func Place(taken []Rect, n int) []Rect {
	all := append([]Rect(nil), taken...)
	out := make([]Rect, 0, n)
	from := 0
	for range n {
		i := firstFree(all, from)
		x, y := Cell(i)
		r := Rect{x, y, DefaultW, DefaultH}
		all = append(all, r)
		out = append(out, r)
		from = i + 1
	}
	return out
}

// maxRow bounds the rows searched; past it a column counts as full.
const maxRow = 1 << 40

// firstFree returns the first cell at or after from that is clear of all. If
// no column has a free row below maxRow, it returns from: the block then lies
// under a rectangle that covers the whole grid. That is deliberate. Refusing
// instead would let one absurd stored layout block every later node.add and
// the placement migration, which runs when the store opens.
func firstFree(all []Rect, from int) int {
	best := -1
	for c := range Cols {
		row := from / Cols
		if c < from%Cols {
			row++
		}
		for row < maxRow {
			x, y := Cell(row*Cols + c)
			r := Rect{x, y, DefaultW, DefaultH}
			next := row
			for _, o := range all {
				if !Hits(r, []Rect{o}) {
					continue
				}
				// The first row whose cell starts below o and its margin.
				q := (o.Y + o.H + Margin - Y0) / PitchY
				switch {
				case q >= maxRow:
					next = maxRow
				case q > float64(next):
					next = int(q)
					if float64(next) < q {
						next++
					}
				}
				if next <= row {
					next = row + 1
				}
			}
			if next == row {
				break
			}
			row = next
		}
		if row < maxRow && (best < 0 || row*Cols+c < best) {
			best = row*Cols + c
		}
	}
	if best < 0 {
		return from
	}
	return best
}
