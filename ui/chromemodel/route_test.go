package chromemodel

import (
	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/inkmodel"
	"github.com/lawzava/schematic/ui/scene"
	"testing"
)

func TestM1_11EveryToolAndPointerRoute(t *testing.T) {
	for _, tc := range []struct {
		tool              string
		mouse, touch, pen inkmodel.Route
	}{
		{Select, inkmodel.Gesture, inkmodel.Gesture, inkmodel.Draw},
		{Hand, inkmodel.Gesture, inkmodel.Gesture, inkmodel.Gesture},
		{Add, inkmodel.Gesture, inkmodel.Gesture, inkmodel.Gesture},
		{Connect, inkmodel.Gesture, inkmodel.Gesture, inkmodel.Gesture},
		{Pen, inkmodel.Draw, inkmodel.Draw, inkmodel.Draw},
		{Eraser, inkmodel.Erase, inkmodel.Erase, inkmodel.Erase},
		{Note, inkmodel.Gesture, inkmodel.Gesture, inkmodel.Gesture},
	} {
		for typ, want := range map[string]inkmodel.Route{"mouse": tc.mouse, "touch": tc.touch, "pen": tc.pen} {
			t.Run(tc.tool+"/"+typ, func(t *testing.T) {
				s := &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", W: 100, H: 100}, {ID: "b", X: 200, W: 100, H: 100}}}
				var tools Tools
				var router inkmodel.Router
				tools.Set(tc.tool)
				for _, kind := range []string{"pointerdown", "pointermove", "pointerup"} {
					x := 20.0
					if kind != "pointerdown" {
						x = 220
					}
					got, _, pair := tools.Route(&router, s, inkmodel.Sample{Kind: kind, PointerType: typ, ID: 1, Buttons: 1}, camera.Point{X: x, Y: 20}, tc.tool == Pen, tc.tool == Eraser)
					if got != want {
						t.Fatalf("%s route=%v want %v", kind, got, want)
					}
					if tc.tool == Connect && kind == "pointerup" && pair != (Pair{"a", "b"}) {
						t.Fatalf("pair=%+v", pair)
					}
				}
				if tc.tool == Hand && (s.Cam.X != 200 || s.Block("a").X != 0) {
					t.Fatal("hand failed to pan without moving block")
				}
				if tc.tool == Connect && (s.Cam.X != 0 || s.Block("a").X != 0) {
					t.Fatal("connect moved canvas")
				}
			})
		}
	}
}

func TestM1_11TapDoesNotConnectOrRejectItself(t *testing.T) {
	s := &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", W: 100, H: 100}}}
	var tools Tools
	tools.Set(Connect)
	tools.Input(s, "pointerdown", 1, camera.Point{X: 20, Y: 20})
	if pair := tools.Input(s, "pointerup", 1, camera.Point{X: 20, Y: 20}); pair != (Pair{}) {
		t.Fatalf("self-pair=%+v", pair)
	}
	tools.Reject(Pair{From: "a", To: "a"}, "self connect")
	if tools.InvalidEdge() != nil {
		t.Fatal("tap showed red attempt")
	}
}

func TestM1_11ToolRoutingPreservesInkAndPalmRejection(t *testing.T) {
	s := &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", W: 100, H: 100}, {ID: "b", X: 200, W: 100, H: 100}}}
	var tools Tools
	var router inkmodel.Router
	tools.Set(Connect)
	sample := func(kind, typ string, id int, x float64) Pair {
		_, _, p := tools.Route(&router, s, inkmodel.Sample{Kind: kind, PointerType: typ, ID: id, Buttons: 1}, camera.Point{X: x, Y: 20}, false, false)
		return p
	}
	sample("pointerdown", "touch", 1, 20)
	sample("pointermove", "touch", 1, 220)
	if p := sample("pointerup", "touch", 1, 220); p.From != "a" || p.To != "b" {
		t.Fatal(p)
	}
	if s.Block("a").X != 0 || s.Cam.X != 0 {
		t.Fatal("connect mutated scene")
	}
	sample("pointerdown", "touch", 2, 20)
	sample("pointerdown", "pen", 3, 20)
	sample("pointerup", "pen", 3, 20)
	if p := sample("pointerup", "touch", 2, 220); p.From != "" {
		t.Fatal("palm made a connection")
	}
	sample("pointerdown", "touch", 4, 20)
	sample("pointercancel", "touch", 4, 20)
	if p := sample("pointerup", "touch", 4, 220); p.From != "" {
		t.Fatal("cancelled gesture submitted")
	}
	tools.Set(Hand)
	sample("pointerdown", "mouse", 5, 20)
	sample("pointermove", "mouse", 5, 40)
	sample("pointerup", "mouse", 5, 40)
	if s.Cam.X != 20 || s.Block("a").X != 0 {
		t.Fatal("hand did not pan cleanly")
	}
}

func TestM1_11TwoFingerConnectDoesNotSubmit(t *testing.T) {
	s := &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", W: 100, H: 100}, {ID: "b", X: 200, W: 100, H: 100}}}
	var tools Tools
	var r inkmodel.Router
	tools.Set(Connect)
	tools.Route(&r, s, inkmodel.Sample{Kind: "pointerdown", PointerType: "touch", ID: 1}, camera.Point{X: 20, Y: 20}, false, false)
	tools.Route(&r, s, inkmodel.Sample{Kind: "pointerdown", PointerType: "touch", ID: 2}, camera.Point{X: 220, Y: 20}, false, false)
	_, _, pair := tools.Route(&r, s, inkmodel.Sample{Kind: "pointerup", PointerType: "touch", ID: 1}, camera.Point{X: 220, Y: 20}, false, false)
	if pair.From != "" {
		t.Fatalf("two finger gesture connected: %+v", pair)
	}
}

func TestM1_11RejectedConnectionCanBeDismissed(t *testing.T) {
	var tools Tools
	tools.Set(Connect)
	tools.Reject(Pair{From: "a", To: "b"}, "Server reason")
	edge := tools.InvalidEdge()
	if edge == nil || !edge.Invalid || edge.Message != "Server reason" || edge.From != "a" || edge.To != "b" {
		t.Fatalf("invalid edge=%+v", edge)
	}
	tools.Set(Select)
	if tools.InvalidEdge() != nil {
		t.Fatal("switching tools left a phantom edge")
	}
	tools.Set(Connect)
	tools.Reject(Pair{From: "a", To: "b"}, "Server reason")
	s := &scene.Scene{Cam: camera.New()}
	var r inkmodel.Router
	tools.Route(&r, s, inkmodel.Sample{Kind: "pointerdown", PointerType: "mouse", ID: 1, Buttons: 1}, camera.Point{}, false, false)
	if tools.InvalidEdge() != nil {
		t.Fatal("new connection attempt retained previous rejection")
	}
}

func TestM1_11PenToolFingerPinchAndPalmDiscardStroke(t *testing.T) {
	for _, tool := range []string{Pen, Eraser} {
		t.Run(tool, func(t *testing.T) {
			s := &scene.Scene{Cam: camera.New()}
			var tools Tools
			var r inkmodel.Router
			tools.Set(tool)
			send := func(kind, typ string, id int, x float64) inkmodel.Route {
				got, _, _ := tools.Route(&r, s, inkmodel.Sample{Kind: kind, PointerType: typ, ID: id, Buttons: 1}, camera.Point{X: x, Y: 300}, tool == Pen, tool == Eraser)
				return got
			}
			ink := inkmodel.Draw
			if tool == Eraser {
				ink = inkmodel.Erase
			}
			if got := send("pointerdown", "touch", 1, 300); got != ink {
				t.Fatalf("one finger route=%v want %v", got, ink)
			}
			send("pointermove", "touch", 1, 310)
			if got := send("pointerdown", "touch", 2, 400); got != inkmodel.Gesture {
				t.Fatalf("second finger route=%v want Gesture", got)
			}
			if got := r.TakeRevoked(); len(got) != 1 || got[0] != 1 {
				t.Fatalf("revoked=%v want [1]", got)
			}
			if got := send("pointermove", "touch", 1, 210); got != inkmodel.Gesture || s.Cam.Zoom <= 1 {
				t.Fatalf("pair did not pinch: route=%v cam=%+v", got, s.Cam)
			}
			send("pointerup", "touch", 1, 210)
			send("pointerup", "touch", 2, 400)

			send("pointerdown", "touch", 3, 300)
			if got := send("pointerdown", "pen", 4, 50); got != ink {
				t.Fatalf("pen route=%v want %v", got, ink)
			}
			if got := r.TakeRevoked(); len(got) != 1 || got[0] != 3 {
				t.Fatalf("palm revoked=%v want [3]", got)
			}
			if got := send("pointermove", "touch", 3, 500); got != inkmodel.Ignore {
				t.Fatalf("palm route=%v want Ignore", got)
			}
			if got := send("pointerdown", "touch", 5, 300); got != inkmodel.Ignore {
				t.Fatalf("touch during pen route=%v want Ignore", got)
			}
		})
	}
}
