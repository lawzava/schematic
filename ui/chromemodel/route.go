package chromemodel

import (
	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/inkmodel"
	"github.com/lawzava/schematic/ui/scene"
)

// Route reuses the ink router's contact lifetime and palm rejection. Hand
// and connect gestures run on a surface without blocks so they cannot drag
// semantic content. Only Select and Pen draw with a physical pen.
func (t *Tools) Route(r *inkmodel.Router, s *scene.Scene, e inkmodel.Sample, p camera.Point, pen, eraser bool) (inkmodel.Route, camera.Point, Pair) {
	target := s
	if t.Mode() == Connect && e.Kind == "pointerdown" {
		t.ClearRejection()
	}
	if t.Mode() == Hand || t.Mode() == Connect {
		t.hand.Cam = s.Cam
		target = &t.hand
	}
	if e.Kind == "blur" {
		t.source = ""
		t.contacts = nil
		t.hand.Abort()
	}
	if e.Kind == "pointerdown" && e.PointerType == "pen" {
		t.source = ""
		t.contacts = nil
		s.Abort()
	}
	route, world := r.InputTool(target, e, p, pen, eraser, t.Mode() == Select || t.Mode() == Pen)
	var pair Pair
	if target != s && route == inkmodel.Gesture {
		if t.Mode() == Hand {
			s.Cam = target.Cam
		} else {
			pair = t.Input(s, e.Kind, e.ID, p)
		}
	}
	if t.Mode() == Connect && route != inkmodel.Gesture && (e.Kind == "pointerup" || e.Kind == "pointercancel" || e.Kind == "lostpointercapture") {
		t.Input(s, e.Kind, e.ID, p)
	}
	return route, world, pair
}
