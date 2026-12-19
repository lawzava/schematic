package scene

import (
	"fmt"
	"math"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
)

func overlaps(a, b *Block) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func TestInvalidLabelLeavesArrowAndBlocksClear(t *testing.T) {
	s := &Scene{Blocks: []*Block{{ID: "a", W: 176, H: 96}, {ID: "b", X: 208, W: 176, H: 96}}}
	e := Edge{From: "a", To: "b", Invalid: true}
	// The gap is narrower than the label. Another label occupies the top.
	taken := camera.Rect{X0: 140, X1: 240, Y0: -48, Y1: 0}
	p := s.LabelSpot(e, 64, 24, taken)
	if p.Y-12 <= 96 || p.Y > 130 || math.Abs(p.X-192) > 1 {
		t.Fatalf("want label just below gap, got %v", p)
	}
}

// Issue #95: each Add put the block at the same world point, so new blocks
// stacked. FreeSpot gives the next one a free place near the centre.
func TestFreeSpotAvoidsBlocksNearTheCentre(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	centre := camera.Point{X: 280, Y: 88}
	var placed []*Block
	for i := 0; i < 6; i++ {
		x, y := s.FreeSpot(centre, 176, 96)
		b := &Block{ID: string(rune('a' + i)), X: x, Y: y, W: 176, H: 96}
		for _, o := range placed {
			if overlaps(b, o) {
				t.Fatalf("block %d at (%v,%v) overlaps %s at (%v,%v)", i, x, y, o.ID, o.X, o.Y)
			}
		}
		placed = append(placed, b)
		s.Replace(append([]*Block(nil), placed...), nil)
	}
	if first := placed[0]; first.X != centre.X-88 || first.Y != centre.Y-48 {
		t.Fatalf("on an empty canvas the block is not centred: %+v", first)
	}
	for _, b := range placed {
		if dx, dy := b.X+88-centre.X, b.Y+48-centre.Y; dx*dx+dy*dy > 600*600 {
			t.Fatalf("block %s is far from the centre: %+v", b.ID, b)
		}
	}
}

func TestFreeSpotKeepsClearOfExistingBlocks(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{{ID: "x", X: 192, Y: 40, W: 176, H: 96}}, nil)
	x, y := s.FreeSpot(camera.Point{X: 280, Y: 88}, 176, 96)
	b := &Block{X: x, Y: y, W: 176, H: 96}
	grown := &Block{X: 192 - 16, Y: 40 - 16, W: 176 + 32, H: 96 + 32}
	if overlaps(b, grown) {
		t.Fatalf("new block at (%v,%v) is within 16 dp of the old one", x, y)
	}
}

// Issue #126: a new block landed on top of an arrow and its label. When a
// spot clear of the arrows exists near the centre, the block takes it.
func TestFreeSpotAvoidsEdgesAndTheirLabels(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	// Two blocks far apart with an arrow across the centre.
	s.Replace([]*Block{
		{ID: "a", X: -600, Y: 40, W: 176, H: 96},
		{ID: "b", X: 600, Y: 40, W: 176, H: 96},
	}, []Edge{{ID: "e", From: "a", To: "b", Label: "invoke"}})
	centre := camera.Point{X: 88, Y: 88} // on the arrow
	x, y := s.FreeSpot(centre, 176, 96)
	from, to := s.EdgeEnds(s.Edges[0])
	r := camera.Rect{X0: x, Y0: y, X1: x + 176, Y1: y + 96}
	if d := segmentRectDistance(from, to, r); d < placeEdgeGap {
		t.Fatalf("new block at (%v,%v) is %v dp from the arrow, want at least %v", x, y, d, placeEdgeGap)
	}
	if dx, dy := x+88-centre.X, y+48-centre.Y; dx*dx+dy*dy > 300*300 {
		t.Fatalf("new block at (%v,%v) is far from the centre", x, y)
	}
	// The label plate sits at the middle of the arrow: the block is clear
	// of it too.
	mid := s.LabelSpot(s.Edges[0], 64, 24)
	plate := &Block{X: mid.X - 32, Y: mid.Y - 12, W: 64, H: 24}
	if overlaps(&Block{X: x, Y: y, W: 176, H: 96}, plate) {
		t.Fatalf("new block at (%v,%v) covers the label at %+v", x, y, mid)
	}
}

// Issue #125: on a phone, Add put the block beside the two columns, half off
// the screen, when that spot was nearer the centre than the free row below.
// The block stays inside the visible width; a vertical pan shows it.
func TestFreeSpotInKeepsANewBlockInsideAPhoneWidth(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	// Four full rows of the two-column grid, with arrows down each column
	// and across the first row.
	var blocks []*Block
	var edges []Edge
	for i := 0; i < 8; i++ {
		blocks = append(blocks, &Block{ID: fmt.Sprintf("b%d", i), X: 40 + float64(i%2)*272, Y: 40 + float64(i/2)*160, W: 176, H: 96})
		if i >= 2 {
			edges = append(edges, Edge{ID: fmt.Sprintf("e%d", i), From: fmt.Sprintf("b%d", i-2), To: fmt.Sprintf("b%d", i), Label: "data-api"})
		}
	}
	edges = append(edges, Edge{ID: "e1", From: "b0", To: "b1", Label: "invoke"})
	s.Replace(blocks, edges)
	view := camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}
	s.FitViewIn(view, 12)
	tl := s.Cam.ToWorld(camera.Point{X: view.X0 + 12, Y: view.Y0 + 12})
	br := s.Cam.ToWorld(camera.Point{X: view.X1 - 12, Y: view.Y1 - 12})
	visible := camera.Rect{X0: tl.X, Y0: tl.Y, X1: br.X, Y1: br.Y}
	centre := camera.Point{X: (tl.X + br.X) / 2, Y: (tl.Y + br.Y) / 2}
	x, y := s.FreeSpotIn(centre, 176, 96, visible)
	t.Logf("visible %+v, new block at (%v,%v)", visible, x, y)
	if x < visible.X0-1e-9 || x+176 > visible.X1+1e-9 {
		t.Fatalf("new block spans x %v..%v, outside the visible %v..%v", x, x+176, visible.X0, visible.X1)
	}
	if s.blocked(x, y, 176, 96, placeGap) {
		t.Fatalf("new block at (%v,%v) is within %v dp of a block", x, y, placeGap)
	}
	if s.onEdge(x, y, 176, 96, placeEdgeGap) {
		t.Fatalf("new block at (%v,%v) is within %v dp of an arrow", x, y, placeEdgeGap)
	}
	// A visible rectangle narrower than the block constrains nothing.
	if x2, y2 := s.FreeSpotIn(centre, 176, 96, camera.Rect{X0: 0, X1: 100}); s.blocked(x2, y2, 176, 96, placeGap) {
		t.Fatalf("narrow view: block at (%v,%v) hits a block", x2, y2)
	}
}

// With arrows everywhere near the centre, a block still goes next to it,
// clear of blocks.
func TestFreeSpotFallsBackToBlocksOnlyWhenArrowsAreEverywhere(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	var blocks []*Block
	var edges []Edge
	// A fan of arrows through the centre from a ring of far blocks.
	for i := 0; i < 24; i++ {
		ang := float64(i) * math.Pi / 12
		blocks = append(blocks, &Block{ID: fmt.Sprintf("b%02d", i), X: 2000 * math.Cos(ang), Y: 2000 * math.Sin(ang), W: 176, H: 96})
		if i >= 12 {
			edges = append(edges, Edge{ID: fmt.Sprintf("e%02d", i), From: fmt.Sprintf("b%02d", i-12), To: fmt.Sprintf("b%02d", i)})
		}
	}
	s.Replace(blocks, edges)
	x, y := s.FreeSpot(camera.Point{X: 0, Y: 0}, 176, 96)
	if x != -88 || y != -48 {
		t.Fatalf("spot = (%v,%v), want the centre spot", x, y)
	}
}

// Issue #95: the data-api label sat on the target block's title. The label
// moves along the arrow to where it covers no block.
func TestLabelSpotKeepsTheLabelOffBlocks(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	// A short diagonal arrow: the midpoint plate would touch the blocks.
	s.Replace([]*Block{
		{ID: "a", X: 0, Y: 0, W: 176, H: 96},
		{ID: "b", X: 180, Y: 120, W: 176, H: 96},
		{ID: "c", X: 150, Y: 300, W: 176, H: 96},
	}, nil)
	e := Edge{From: "a", To: "c", Label: "data-api"}
	w, h := 60.0, 22.0
	p := s.LabelSpot(e, w, h)
	plate := &Block{X: p.X - w/2, Y: p.Y - h/2, W: w, H: h}
	for _, b := range s.Blocks {
		if overlaps(plate, b) {
			t.Fatalf("label at %+v covers block %s", p, b.ID)
		}
	}
	from, to := s.EdgeEnds(e)
	if !between(p, from, to) {
		t.Fatalf("label at %+v is not on the arrow %+v -> %+v", p, from, to)
	}
}

func TestLabelSpotIsTheMidpointWhenThatIsClear(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{{ID: "a", X: 0, Y: 0, W: 176, H: 96}, {ID: "b", X: 400, Y: 0, W: 176, H: 96}}, nil)
	p := s.LabelSpot(Edge{From: "a", To: "b"}, 50, 20)
	if p.X != 288 || p.Y != 48 {
		t.Fatalf("label at %+v, want the midpoint (288, 48)", p)
	}
}

func between(p, a, b camera.Point) bool {
	const eps = 1e-6
	cross := (b.X-a.X)*(p.Y-a.Y) - (b.Y-a.Y)*(p.X-a.X)
	if cross > eps*1e4 || cross < -eps*1e4 {
		return false
	}
	return p.X >= min(a.X, b.X)-eps && p.X <= max(a.X, b.X)+eps && p.Y >= min(a.Y, b.Y)-eps && p.Y <= max(a.Y, b.Y)+eps
}

// Issue #95 (phone): after the sheet was dismissed with the block still
// selected, a tap on that block did nothing. Every tap on a block counts, so
// the inspector can tell a new tap from a selection that did not change.
func TestTapOnABlockCounts(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{{ID: "a", X: 0, Y: 0, W: 176, H: 96}}, nil)
	tap := func() {
		s.Down(1, camera.Point{X: 50, Y: 50})
		s.Up(1)
	}
	tap()
	if s.Selected != "a" || s.Taps != 1 {
		t.Fatalf("selected=%q taps=%d", s.Selected, s.Taps)
	}
	tap()
	if s.Selected != "a" || s.Taps != 2 {
		t.Fatalf("second tap: selected=%q taps=%d", s.Selected, s.Taps)
	}
	// A drag is not a tap.
	s.Down(1, camera.Point{X: 50, Y: 50})
	s.Move(1, camera.Point{X: 90, Y: 50})
	s.Up(1)
	if s.Taps != 2 {
		t.Fatalf("a drag counted as a tap: %d", s.Taps)
	}
}

// Issue #72: new blocks from a prompt come into view; blocks that were there
// before do not count, and the first snapshot adds nothing to show.
func TestReplaceReportsAddedBlocksAndShowBringsThemIntoView(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	if added := s.Replace([]*Block{{ID: "a", X: 40, Y: 40, W: 176, H: 96}}, nil); len(added) != 1 || added[0] != "a" {
		t.Fatalf("added = %v", added)
	}
	added := s.Replace([]*Block{
		{ID: "a", X: 40, Y: 40, W: 176, H: 96},
		{ID: "b", X: 344, Y: 40, W: 176, H: 96},
		{ID: "c", X: 648, Y: 40, W: 176, H: 96},
	}, nil)
	if len(added) != 2 || added[0] != "b" || added[1] != "c" {
		t.Fatalf("added = %v", added)
	}
	view := camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}
	if !s.Show(added, view, 12) {
		t.Fatal("the camera did not move")
	}
	for _, id := range added {
		b := s.Block(id)
		tl := s.Cam.ToScreen(camera.Point{X: b.X, Y: b.Y})
		br := s.Cam.ToScreen(camera.Point{X: b.X + b.W, Y: b.Y + b.H})
		if tl.X < 12-1e-9 || tl.Y < 164-1e-9 || br.X > 378+1e-9 || br.Y > 688+1e-9 {
			t.Fatalf("block %s at %+v..%+v is outside the view", id, tl, br)
		}
	}
	if s.Show(added, view, 12) {
		t.Fatal("moved again for blocks already in view")
	}
	if s.Show([]string{"gone"}, view, 12) {
		t.Fatal("moved for an unknown block")
	}
}

func TestFitViewInUsesTheFreeCanvas(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{{ID: "a", X: 40, Y: 40, W: 176, H: 96}, {ID: "b", X: 344, Y: 40, W: 176, H: 96}}, nil)
	view := camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}
	s.FitViewIn(view, 12)
	for _, b := range s.Blocks {
		tl := s.Cam.ToScreen(camera.Point{X: b.X, Y: b.Y})
		br := s.Cam.ToScreen(camera.Point{X: b.X + b.W, Y: b.Y + b.H})
		if tl.X < 12-1e-9 || tl.Y < 164-1e-9 || br.X > 378+1e-9 || br.Y > 688+1e-9 {
			t.Fatalf("block %s at %+v..%+v is outside the view", b.ID, tl, br)
		}
	}
}

// Issue #117: three edges whose only free stretch is the same gap between two
// blocks each get a label that no other label covers. Shorter edges place
// first (they have fewer spots); the others move along their arrows.
func TestLabelSpotAvoidsLabelsAlreadyPlaced(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{
		{ID: "store", X: 0, Y: 0, W: 176, H: 96},
		{ID: "mail", X: 300, Y: 0, W: 176, H: 96},
		{ID: "report", X: 600, Y: 0, W: 176, H: 96},
		{ID: "web", X: 900, Y: 0, W: 176, H: 96},
	}, []Edge{
		{ID: "e1", From: "report", To: "store", Label: "data-api"},
		{ID: "e2", From: "web", To: "store", Label: "data-api"},
		{ID: "e3", From: "report", To: "mail", Label: "outbound"},
	})
	const w, h = 60.0, 18.0
	var taken []camera.Rect
	for _, e := range s.LabelOrder() {
		p := s.LabelSpot(e, w, h, taken...)
		r := camera.Rect{X0: p.X - w/2, Y0: p.Y - h/2, X1: p.X + w/2, Y1: p.Y + h/2}
		for _, q := range taken {
			if r.X0 < q.X1 && q.X0 < r.X1 && r.Y0 < q.Y1 && q.Y0 < r.Y1 {
				t.Errorf("%s's label at %v overlaps a label at %v", e.ID, r, q)
			}
		}
		from, to := s.EdgeEnds(e)
		if !between(p, from, to) {
			t.Errorf("%s's label at %+v is not on its arrow", e.ID, p)
		}
		taken = append(taken, r)
	}
}
