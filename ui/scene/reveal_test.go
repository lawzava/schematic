package scene

import (
	"testing"

	"github.com/lawzava/schematic/ui/camera"
)

func TestRevealPansTheCameraToTheBlock(t *testing.T) {
	s := &Scene{Cam: camera.Camera{X: 0, Y: 600, Zoom: 1}}
	s.Replace([]*Block{{ID: "a", X: 40, Y: 40, W: 176, H: 96}}, nil)
	view := camera.Rect{X0: 0, Y0: 72, X1: 390, Y1: 360}
	if !s.Reveal("a", view, 8) {
		t.Fatal("the camera did not move")
	}
	b := s.Cam.ToScreen(camera.Point{X: 40, Y: 40 + 96})
	if b.Y > 360-8+1e-9 {
		t.Fatalf("block bottom at %.1f", b.Y)
	}
	if s.Reveal("a", view, 8) {
		t.Fatal("a visible block moved again")
	}
	if s.Reveal("nope", view, 8) {
		t.Fatal("moved for an unknown block")
	}
}
