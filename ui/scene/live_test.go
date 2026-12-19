package scene

import "testing"

func TestPressOnBlockSelectsIt(t *testing.T) {
	s := newScene()
	if s.Selected != "" {
		t.Fatalf("selected = %q at start", s.Selected)
	}
	s.Down(1, pt(120, 120))
	if s.Selected != "a" {
		t.Fatalf("selected = %q, want a", s.Selected)
	}
	s.Up(1)
	if s.Selected != "a" {
		t.Fatal("selection must survive release")
	}
	s.Down(1, pt(420, 120))
	s.Up(1)
	if s.Selected != "b" {
		t.Fatalf("selected = %q, want b", s.Selected)
	}
}

func TestTapOnEmptyCanvasClearsSelectionButPanKeepsIt(t *testing.T) {
	s := newScene()
	s.Select("a")
	s.Down(1, pt(300, 400))
	s.Move(1, pt(340, 440))
	s.Up(1)
	if s.Selected != "a" {
		t.Fatal("panning must not clear the selection")
	}
	s.Down(1, pt(300, 400))
	s.Move(1, pt(301, 400)) // jitter below the tap threshold
	s.Up(1)
	if s.Selected != "" {
		t.Fatalf("tap on empty canvas should clear the selection, got %q", s.Selected)
	}
}

func TestDragEndRecordsOneDrop(t *testing.T) {
	s := newScene()
	s.Down(1, pt(120, 120))
	for i := 1; i <= 10; i++ {
		s.Move(1, pt(120+float64(i)*10, 120))
		if d := s.TakeDrops(); len(d) != 0 {
			t.Fatalf("no drop is reported while dragging, got %+v", d)
		}
	}
	s.Up(1)
	d := s.TakeDrops()
	if len(d) != 1 {
		t.Fatalf("drops = %+v", d)
	}
	if d[0].ID != "a" || !near(d[0].X, 200) || !near(d[0].Y, 100) || d[0].W != 100 || d[0].H != 50 {
		t.Fatalf("drop = %+v", d[0])
	}
	if len(s.TakeDrops()) != 0 {
		t.Fatal("drops are taken once")
	}
}

func TestTapOnBlockIsNotADrop(t *testing.T) {
	s := newScene()
	s.Down(1, pt(120, 120))
	s.Move(1, pt(121, 121))
	s.Up(1)
	if d := s.TakeDrops(); len(d) != 0 {
		t.Fatalf("a tap must not write layout: %+v", d)
	}
	if b := s.Block("a"); !near(b.X, 100) || !near(b.Y, 100) {
		t.Fatalf("a tap must not nudge the block: %+v", b)
	}
}

func TestSecondFingerEndsDragWithADrop(t *testing.T) {
	s := newScene()
	s.Down(1, pt(120, 120))
	s.Move(1, pt(220, 120))
	s.Down(2, pt(600, 400)) // pinch starts: the drag is over
	if d := s.TakeDrops(); len(d) != 1 || !near(d[0].X, 200) {
		t.Fatalf("drops = %+v", d)
	}
	s.Up(2)
	s.Up(1)
	if len(s.TakeDrops()) != 0 {
		t.Fatal("no second drop")
	}
}

func TestCancelEndsDragWithADrop(t *testing.T) {
	s := newScene()
	s.Down(1, pt(120, 120))
	s.Move(1, pt(220, 120))
	s.Cancel()
	if d := s.TakeDrops(); len(d) != 1 {
		t.Fatalf("drops = %+v", d)
	}
}

func TestReplaceKeepsCameraSelectionAndDraggedBlock(t *testing.T) {
	s := newScene()
	s.Cam = s.Cam.Panned(30, 40)
	s.Down(1, pt(160, 170)) // block a under the panned camera
	s.Move(1, pt(260, 170))
	moved := s.Block("a").X

	s.Replace(
		[]*Block{{ID: "a", X: 0, Y: 0, W: 100, H: 50, Label: "new"}, {ID: "b", X: 500, Y: 100, W: 100, H: 50}, {ID: "c", X: 0, Y: 300, W: 100, H: 50}},
		[]Edge{{ID: "e", From: "a", To: "b", Label: "http"}},
	)
	if s.Cam.X != 30 || s.Cam.Y != 40 {
		t.Fatalf("camera changed: %+v", s.Cam)
	}
	if s.Selected != "a" {
		t.Fatalf("selected = %q", s.Selected)
	}
	if a := s.Block("a"); a.X != moved || a.Label != "new" {
		t.Fatalf("dragged block must keep its live position but take new content: %+v (moved %v)", a, moved)
	}
	if len(s.Blocks) != 3 || len(s.Edges) != 1 {
		t.Fatalf("blocks=%d edges=%d", len(s.Blocks), len(s.Edges))
	}
	s.Move(1, pt(300, 170)) // the drag goes on with the replaced block
	s.Up(1)
	if d := s.TakeDrops(); len(d) != 1 || d[0].ID != "a" {
		t.Fatalf("drops = %+v", d)
	}
}

func TestReplaceDropsSelectionOfRemovedBlockAndKeepsZOrder(t *testing.T) {
	s := newScene()
	s.Select("a")
	s.Down(1, pt(120, 120)) // raise a
	s.Up(1)
	if s.Blocks[len(s.Blocks)-1].ID != "a" {
		t.Fatal("setup: a should be on top")
	}
	s.Replace([]*Block{{ID: "a", W: 1, H: 1}, {ID: "b", W: 1, H: 1}, {ID: "n", W: 1, H: 1}}, nil)
	if s.Blocks[len(s.Blocks)-1].ID != "n" || s.Blocks[0].ID != "b" || s.Blocks[1].ID != "a" {
		t.Fatalf("order = %v %v %v: existing blocks keep their order, new ones go on top", s.Blocks[0].ID, s.Blocks[1].ID, s.Blocks[2].ID)
	}
	s.Replace([]*Block{{ID: "b", W: 1, H: 1}}, nil)
	if s.Selected != "" {
		t.Fatalf("selected = %q after its block was removed", s.Selected)
	}
}

func TestReplaceWhileDraggingRemovedBlockCancelsDrag(t *testing.T) {
	s := newScene()
	s.Down(1, pt(120, 120))
	s.Move(1, pt(220, 120))
	s.Replace([]*Block{{ID: "b", X: 400, Y: 100, W: 100, H: 50}}, nil)
	s.Move(1, pt(300, 120)) // must not panic
	s.Up(1)
	if d := s.TakeDrops(); len(d) != 0 {
		t.Fatalf("drops = %+v", d)
	}
}

func TestEdgeLook(t *testing.T) {
	ok := Edge{From: "a", To: "b", Label: "data-api"}
	if l := ok.Look(); l.Red || l.Text != "data-api" {
		t.Fatalf("valid edge look = %+v", l)
	}
	bad := Edge{From: "a", To: "b", Label: "data-api", Invalid: true, Message: "Data does not consume events."}
	if l := bad.Look(); !l.Red || l.Text != "Invalid" {
		t.Fatalf("invalid edge look = %+v", l)
	}
	// An invalid edge without a message must still say something.
	if l := (Edge{Invalid: true}).Look(); !l.Red || l.Text == "" {
		t.Fatalf("invalid edge without message = %+v", l)
	}
}
