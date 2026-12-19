package inkmodel

import (
	"testing"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

func TestFramePalmBeforePenCancelsDragAndPan(t *testing.T) {
	for _, start := range []camera.Point{{X: 20, Y: 20}, {X: 300, Y: 300}} {
		s := &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", W: 100, H: 100}}}
		var r Router
		send := func(kind string, id int, typ string, at camera.Point) Route {
			route, _ := r.Input(s, Sample{Kind: kind, ID: id, PointerType: typ, Buttons: 1}, at, false, false)
			return route
		}
		send("pointerdown", 1, "touch", start)
		send("pointermove", 1, "touch", camera.Point{X: start.X + 20, Y: start.Y})
		if send("pointerdown", 2, "pen", camera.Point{X: 50, Y: 50}) != Draw {
			t.Fatal("pen did not draw")
		}
		cam := s.Cam
		for _, kind := range []string{"pointermove", "pointerup"} {
			if send(kind, 1, "touch", camera.Point{X: 500, Y: 500}) != Ignore {
				t.Fatal("palm still routes to gestures")
			}
		}
		if s.Cam != cam || s.Block("a").X != 0 || len(s.TakeDrops()) != 0 {
			t.Fatalf("palm changed scene or emitted a drop: camera=%+v block=%+v", s.Cam, s.Block("a"))
		}
		send("pointerup", 2, "pen", camera.Point{X: 60, Y: 50})
		send("pointerdown", 3, "touch", camera.Point{X: 20, Y: 20})
		send("pointermove", 3, "touch", camera.Point{X: 50, Y: 20})
		send("pointerup", 3, "touch", camera.Point{X: 50, Y: 20})
		if len(s.TakeDrops()) != 1 {
			t.Fatal("fresh finger after pen must gesture normally")
		}
	}
}

func TestFrameStrokeUsesCameraAtDown(t *testing.T) {
	s := &scene.Scene{Cam: camera.Camera{X: 10, Y: 20, Zoom: 2}}
	var r Router
	r.Input(s, Sample{Kind: "pointerdown", ID: 1, PointerType: "pen", Buttons: 1}, camera.Point{X: 30, Y: 40}, false, false)
	s.Cam = camera.New().Panned(100, 200) // a wheel/fit/snapshot cannot bend the stroke
	for _, kind := range []string{"pointermove", "pointerup"} {
		route, p := r.Input(s, Sample{Kind: kind, ID: 1}, camera.Point{X: 50, Y: 60}, false, false)
		if route != Draw || p != (camera.Point{X: 20, Y: 20}) {
			t.Fatalf("%s route=%v world=%+v; want down-camera world (20,20)", kind, route, p)
		}
	}
}
