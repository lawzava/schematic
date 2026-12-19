package inkmodel

import (
	"slices"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

// fingerFrame drives the router the way the frame loop does.
type fingerFrame struct {
	t   *testing.T
	s   *scene.Scene
	r   Router
	pen bool
	era bool
}

func newFingerFrame(t *testing.T, pen, eraser bool) *fingerFrame {
	return &fingerFrame{t: t, s: &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", W: 100, H: 100}}}, pen: pen, era: eraser}
}

func (f *fingerFrame) send(kind string, id int, typ string, x, y float64) Route {
	route, _ := f.r.Input(f.s, Sample{Kind: kind, ID: id, PointerType: typ, Buttons: 1}, camera.Point{X: x, Y: y}, f.pen, f.era)
	return route
}

func TestFrameFingerDrawsWithPenToolAndErasesWithEraser(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pen, era bool
		want     Route
	}{
		{"pen", true, false, Draw},
		{"eraser", false, true, Erase},
		{"select", false, false, Gesture},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFingerFrame(t, tc.pen, tc.era)
			for _, kind := range []string{"pointerdown", "pointermove", "pointerup"} {
				if got := f.send(kind, 1, "touch", 300, 300); got != tc.want {
					t.Fatalf("%s route=%v want %v", kind, got, tc.want)
				}
			}
			if tc.want != Gesture && f.s.Cam != camera.New() {
				t.Fatalf("finger ink moved the camera: %+v", f.s.Cam)
			}
			if got := f.r.TakeRevoked(); len(got) != 0 {
				t.Fatalf("lifted finger was revoked: %v", got)
			}
		})
	}
}

func TestFrameFingerInkIsProvisionalPenInkIsNot(t *testing.T) {
	f := newFingerFrame(t, true, false)
	f.send("pointerdown", 1, "touch", 300, 300)
	if !f.r.Provisional(1) {
		t.Fatal("finger stroke must be held until up")
	}
	f.send("pointerup", 1, "touch", 300, 300)
	if f.r.Provisional(1) {
		t.Fatal("lifted finger still provisional")
	}
	f.send("pointerdown", 2, "pen", 300, 300)
	if f.r.Provisional(2) {
		t.Fatal("pen stroke cannot be revoked and must not be held")
	}
	g := newFingerFrame(t, false, false)
	g.send("pointerdown", 3, "touch", 300, 300)
	if g.r.Provisional(3) {
		t.Fatal("gesture finger is not provisional ink")
	}
}

func TestFrameSecondFingerTurnsFingerStrokeIntoPinch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pen, era bool
	}{{"pen", true, false}, {"eraser", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFingerFrame(t, tc.pen, tc.era)
			f.send("pointerdown", 1, "touch", 300, 300)
			f.send("pointermove", 1, "touch", 310, 300)
			if got := f.send("pointerdown", 2, "touch", 400, 300); got != Gesture {
				t.Fatalf("second finger route=%v want Gesture", got)
			}
			if got := f.r.TakeRevoked(); !slices.Equal(got, []int{1}) {
				t.Fatalf("revoked=%v want [1]", got)
			}
			if f.r.Provisional(1) {
				t.Fatal("revoked stroke still provisional")
			}
			if got := f.send("pointermove", 1, "touch", 210, 300); got != Gesture {
				t.Fatalf("first finger after second landed route=%v want Gesture", got)
			}
			if f.s.Cam.Zoom <= 1 {
				t.Fatalf("fingers spreading apart did not zoom: %+v", f.s.Cam)
			}
			if got := f.send("pointerdown", 3, "touch", 500, 500); got != Gesture {
				t.Fatalf("third finger route=%v want Gesture", got)
			}
			f.send("pointerup", 2, "touch", 400, 300)
			f.send("pointerup", 3, "touch", 500, 500)
			cam := f.s.Cam
			if got := f.send("pointermove", 1, "touch", 250, 300); got != Gesture || f.s.Cam == cam {
				t.Fatalf("remaining finger route=%v did not keep panning", got)
			}
			f.send("pointerup", 1, "touch", 250, 300)
			if f.s.Block("a").X != 0 || len(f.s.TakeDrops()) != 0 {
				t.Fatal("pinch moved a block")
			}
			if got := f.send("pointerdown", 4, "touch", 300, 300); got == Gesture || got == Ignore {
				t.Fatalf("fresh single finger route=%v want ink", got)
			}
		})
	}
}

func TestFramePenDiscardsFingerStrokesAndIgnoresNewFingers(t *testing.T) {
	f := newFingerFrame(t, true, false)
	f.send("pointerdown", 1, "touch", 300, 300)
	f.send("pointermove", 1, "touch", 320, 300)
	if got := f.send("pointerdown", 2, "pen", 50, 50); got != Draw {
		t.Fatalf("pen route=%v want Draw", got)
	}
	if got := f.r.TakeRevoked(); !slices.Equal(got, []int{1}) {
		t.Fatalf("revoked=%v want [1]", got)
	}
	cam := f.s.Cam
	for _, kind := range []string{"pointermove", "pointerup"} {
		if got := f.send(kind, 1, "touch", 500, 500); got != Ignore {
			t.Fatalf("palm %s route=%v want Ignore", kind, got)
		}
	}
	if got := f.send("pointerdown", 3, "touch", 300, 300); got != Ignore {
		t.Fatalf("finger while pen is down route=%v want Ignore", got)
	}
	f.send("pointerup", 3, "touch", 300, 300)
	if f.s.Cam != cam {
		t.Fatal("palm moved the camera")
	}
	f.send("pointerup", 2, "pen", 60, 50)
	if got := f.send("pointerdown", 4, "touch", 300, 300); got != Draw {
		t.Fatalf("finger after pen lifted route=%v want Draw", got)
	}
}

func TestFrameLiftedFingerIsReleasedOnce(t *testing.T) {
	f := newFingerFrame(t, true, false)
	f.send("pointerdown", 1, "touch", 300, 300)
	f.send("pointerdown", 2, "pen", 50, 50)
	f.send("pointerup", 2, "pen", 60, 50)
	if got := f.r.TakeLifted(); len(got) != 0 {
		t.Fatalf("pen up released held output: %v", got)
	}
	f.r.TakeRevoked()
	f.send("pointerdown", 3, "touch", 300, 300)
	f.send("pointerup", 3, "touch", 320, 300)
	if got := f.r.TakeLifted(); !slices.Equal(got, []int{3}) {
		t.Fatalf("lifted=%v want [3]", got)
	}
	if got := f.r.TakeRevoked(); len(got) != 0 {
		t.Fatalf("lifted finger revoked: %v", got)
	}
	f.send("pointerdown", 4, "touch", 300, 300)
	f.send("pointercancel", 4, "touch", 300, 300)
	if got := f.r.TakeRevoked(); !slices.Equal(got, []int{4}) {
		t.Fatalf("cancelled finger revoked=%v want [4]", got)
	}
	if got := f.r.TakeLifted(); len(got) != 0 {
		t.Fatalf("cancelled finger released: %v", got)
	}
}

// A tool switch cancels the router while F1 is still down. F1's held output
// must be revoked, and its later pointerup must not release anything.
func TestFrameToolSwitchRevokesHeldFinger(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pen, era bool
	}{{"pen", true, false}, {"eraser", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFingerFrame(t, tc.pen, tc.era)
			f.send("pointerdown", 1, "touch", 300, 300)
			f.send("pointermove", 1, "touch", 320, 300)
			f.r.Cancel() // pickTool
			f.pen, f.era = false, false
			if got := f.r.TakeRevoked(); !slices.Equal(got, []int{1}) {
				t.Fatalf("tool switch revoked=%v want [1]", got)
			}
			f.send("pointerdown", 2, "pen", 50, 50)
			if got := f.send("pointerup", 1, "touch", 340, 300); got != Ignore {
				t.Fatalf("stale finger up route=%v want Ignore", got)
			}
			if got := f.r.TakeLifted(); len(got) != 0 {
				t.Fatalf("stale finger released held output: %v", got)
			}
		})
	}
}

func TestHoldKeepsFingerChunksUntilReleased(t *testing.T) {
	var h Hold
	a := Stroke{Points: []Point{{X: 1}}}
	h.Chunk(1, a)
	h.Chunk(2, a)
	n := 0
	h.Each(func(int, Stroke) { n++ })
	if n != 2 {
		t.Fatalf("held chunks drawn=%d want 2", n)
	}
	chunks, rows := h.Release(1)
	if len(chunks) != 1 || chunks[0].Points[0] != a.Points[0] || len(rows) != 0 {
		t.Fatalf("release(1)=%v %v", chunks, rows)
	}
	if chunks, _ := h.Release(1); len(chunks) != 0 {
		t.Fatal("release did not forget")
	}
	h.Drop(2)
	if chunks, _ := h.Release(2); len(chunks) != 0 {
		t.Fatal("dropped chunk survived")
	}
}

func TestHoldFingerErasureWaitsForLift(t *testing.T) {
	var h Hold
	if h.Erase(1, "A", true) {
		t.Fatal("provisional erasure sent before lift")
	}
	if h.Erase(1, "A", true) {
		t.Fatal("repeat provisional erasure sent")
	}
	if _, rows := h.Release(1); !slices.Equal(rows, []string{"A"}) {
		t.Fatalf("release rows=%v want [A]", rows)
	}
	if h.Erase(2, "A", false) {
		t.Fatal("released removal sent twice")
	}
	h.Erase(3, "B", true)
	h.Drop(3)
	if _, rows := h.Release(3); len(rows) != 0 {
		t.Fatalf("dropped erasure released: %v", rows)
	}
	if !h.Erase(4, "B", false) {
		t.Fatal("dropped finger erasure blocked a later eraser")
	}
}

// Review finding: a provisional finger erasure of A must not block the mouse
// from committing A, and revoking the finger must not undo the mouse erase.
func TestHoldFingerErasureDoesNotBlockMouse(t *testing.T) {
	var h Hold
	h.Erase(1, "A", true) // F1 touches A
	if !h.Erase(9, "A", false) {
		t.Fatal("mouse erase over A was skipped")
	}
	if h.Erase(9, "A", false) {
		t.Fatal("mouse removal of A sent twice")
	}
	h.Drop(1) // F2 lands and revokes F1
	if h.Erase(9, "A", false) {
		t.Fatal("revoking the finger reopened a sent removal")
	}
	h.Erase(5, "C", true)
	h.Erase(9, "C", false)
	if _, rows := h.Release(5); len(rows) != 0 {
		t.Fatalf("finger re-sent a removal the mouse already sent: %v", rows)
	}
}

func TestHoldQueuedRemovalsSettleAndRetry(t *testing.T) {
	var h Hold
	h.Erase(9, "A", false)
	h.Failed("A")
	if !h.Erase(9, "A", false) {
		t.Fatal("failed removal cannot be retried")
	}
	h.Erase(1, "B", true)
	h.Settle(map[string]bool{})
	if !h.Erase(9, "A", false) {
		t.Fatal("settled removal still blocks")
	}
	if _, rows := h.Release(1); len(rows) != 0 {
		t.Fatalf("finger released a removal for a row that left the snapshot: %v", rows)
	}
}
