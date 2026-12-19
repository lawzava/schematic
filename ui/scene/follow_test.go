package scene

import (
	"testing"
	"time"

	"github.com/lawzava/schematic/ui/camera"
)

var t0 = time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)

func followScene() *Scene {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{
		{ID: "a", X: 40, Y: 40, W: 176, H: 96},
		{ID: "b", X: 344, Y: 40, W: 176, H: 96},
	}, nil)
	return s
}

func inView(s *Scene, id string, v camera.Rect) bool {
	b := s.Block(id)
	tl := s.Cam.ToScreen(camera.Point{X: b.X, Y: b.Y})
	br := s.Cam.ToScreen(camera.Point{X: b.X + b.W, Y: b.Y + b.H})
	return tl.X >= v.X0 && tl.Y >= v.Y0 && br.X <= v.X1 && br.Y <= v.Y1
}

var phoneView = camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}

// Review of #101, finding 1: a drag that starts and ends while the new
// blocks are kept in view used to pause the follow only; the next frame
// panned toward the dragged block. A press ends it.
func TestFollowEndsWhenAGestureStarts(t *testing.T) {
	s := followScene()
	var f Follow
	f.Show(s, []string{"b"}, t0, 2*time.Second, s.Presses)
	// The person drags block a far off screen and lets go, between frames.
	s.Down(1, camera.Point{X: 60, Y: 60})
	s.Move(1, camera.Point{X: 60, Y: 900})
	s.Up(1)
	before := s.Cam
	if f.Step(s, phoneView, 12, t0.Add(100*time.Millisecond), s.Presses) {
		t.Fatalf("the camera moved after a drag: %+v -> %+v", before, s.Cam)
	}
	if f.Active() {
		t.Fatal("the follow is still active after a drag")
	}
}

// Finding 2: typing or focusing a field anywhere in the chrome counts as
// activity; the follow ends before the next frame moves the camera.
func TestFollowEndsOnChromeActivity(t *testing.T) {
	s := followScene()
	var f Follow
	activity := 7
	f.Show(s, []string{"b"}, t0, 2*time.Second, activity)
	activity++ // an input event in the prompt bar
	before := s.Cam
	if f.Step(s, phoneView, 12, t0.Add(10*time.Millisecond), activity) || s.Cam != before {
		t.Fatalf("the camera moved while the person typed: %+v", s.Cam)
	}
}

func TestFollowShowsNewBlocksWithoutActivity(t *testing.T) {
	s := followScene()
	var f Follow
	f.Show(s, []string{"b"}, t0, 2*time.Second, 0)
	if !f.Step(s, phoneView, 12, t0.Add(10*time.Millisecond), 0) || !inView(s, "b", phoneView) {
		t.Fatalf("block b is not in view: %+v", s.Cam)
	}
	if f.Step(s, phoneView, 12, t0.Add(3*time.Second), 0) || f.Active() {
		t.Fatal("the follow outlived its time")
	}
}

// Finding 4: the first fit happened before the prompt bar appeared (it
// shows once /api/llm/settings answers), so blocks stayed behind it. While
// the first layout settles, a smaller free canvas refits; any activity ends
// that.
func TestFirstFitFollowsTheChromeAsItSettles(t *testing.T) {
	s := &Scene{Cam: camera.New()}
	s.Replace([]*Block{{ID: "tall", X: 40, Y: 40, W: 176, H: 400}}, nil)
	var f Follow
	f.Fit(s, t0, 5*time.Second, 0)
	full := camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 780}
	f.Step(s, full, 12, t0, 0)
	if !inView(s, "tall", full) {
		t.Fatalf("not fitted to the first view: %+v", s.Cam)
	}
	// The prompt bar shows up and takes the bottom 80 px.
	shorter := camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}
	if !f.Step(s, shorter, 12, t0.Add(time.Second), 0) || !inView(s, "tall", shorter) {
		t.Fatalf("not refitted when the prompt bar appeared: %+v", s.Cam)
	}
	// After a press, a later change of the chrome leaves the camera alone.
	s.Down(1, camera.Point{X: 5, Y: 5})
	s.Up(1)
	before := s.Cam
	if f.Step(s, camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 500}, 12, t0.Add(2*time.Second), s.Presses) || s.Cam != before {
		t.Fatalf("refitted after the person touched the canvas: %+v", s.Cam)
	}
}

func TestFollowEndsWhenTheCameraMovesElsewhere(t *testing.T) {
	s := followScene()
	var f Follow
	f.Fit(s, t0, 5*time.Second, 0)
	f.Step(s, phoneView, 12, t0, 0)
	s.Wheel(camera.Point{X: 100, Y: 300}, -120) // the person zooms
	before := s.Cam
	if f.Step(s, camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 600}, 12, t0.Add(time.Second), 0) || s.Cam != before {
		t.Fatal("refitted over the person's zoom")
	}
}

// Finding 3: the second finger of a pinch landed while the first was on a
// block; finishDrag counted that as a tap and reopened the inspector.
func TestPinchStartIsNotATap(t *testing.T) {
	s := followScene()
	s.Down(1, camera.Point{X: 60, Y: 60}) // on block a
	s.Down(2, camera.Point{X: 300, Y: 400})
	s.Move(2, camera.Point{X: 340, Y: 440})
	s.Up(2)
	s.Up(1)
	if s.Taps != 0 {
		t.Fatalf("taps = %d after a pinch", s.Taps)
	}
	s.Down(1, camera.Point{X: 60, Y: 60})
	s.Up(1)
	if s.Taps != 1 {
		t.Fatalf("taps = %d after a plain tap", s.Taps)
	}
}
