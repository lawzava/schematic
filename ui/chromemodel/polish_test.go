package chromemodel

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
)

// Issue #95: a refused link showed "model: invalid: ..." in the notice and on
// the canvas.
func TestConnectReasonDropsTheInternalPrefix(t *testing.T) {
	body := `{"code":"invalid","error":"model: invalid: Cannot connect integration.events to users.events: start from a consumer port."}`
	want := "Cannot connect integration.events to users.events: start from a consumer port."
	if got := ConnectReason(400, body); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	nested := `{"error":"model: invalid: operation 0 (edge.connect): model: invalid: port \"x\" is unknown"}`
	if got := ConnectReason(400, nested); got != `Port "x" is unknown` {
		t.Fatalf("nested: got %q", got)
	}
}

// Issue #95: palette blocks got slugs like block-<ulid>.
func TestSlugForDerivesFromTheDisplayName(t *testing.T) {
	cases := []struct {
		name  string
		taken []string
		want  string
	}{
		{"Integration", nil, "integration"},
		{"Nightly report", nil, "nightly-report"},
		{"  Ünïcode & More!! ", nil, "n-code-more"},
		{"Data", []string{"data"}, "data-2"},
		{"Data", []string{"data", "data-2"}, "data-3"},
		{"", nil, "block"},
		{"***", []string{"block"}, "block-2"},
	}
	for _, c := range cases {
		taken := map[string]bool{}
		for _, s := range c.taken {
			taken[s] = true
		}
		if got := SlugFor(c.name, taken); got != c.want {
			t.Errorf("SlugFor(%q, %v) = %q, want %q", c.name, c.taken, got, c.want)
		}
	}
}

func TestAddChangeUsesTheGivenSlug(t *testing.T) {
	body, err := AddChange("tab", "key", 7, "01ARZ", Kind{ID: "users", DisplayName: "Users", Version: 1}, "users-2", camera.Point{X: 500, Y: 300})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Ops []struct{ Args map[string]any }
	}
	if err := json.Unmarshal(body, &c); err != nil {
		t.Fatal(err)
	}
	if c.Ops[0].Args["slug"] != "users-2" || c.Ops[1].Args["x"] != float64(500) || c.Ops[1].Args["y"] != float64(300) {
		t.Fatalf("change = %s", body)
	}
}

// Review of #101, finding 5: two quick Adds of the same kind both picked
// "logic", because the second ran before the refreshed snapshot had the
// first; the server refused the duplicate. Accepted slugs stay reserved
// until the snapshot has their block.
func TestSlugBookReservesAcceptedSlugsUntilTheSnapshotHasThem(t *testing.T) {
	var book SlugBook
	snapshot := map[string]bool{"data": true}
	first := book.Pick("Logic", snapshot)
	if first != "logic" {
		t.Fatalf("first = %q", first)
	}
	book.Accept("n1", first)
	// The snapshot is not refreshed yet.
	if second := book.Pick("Logic", snapshot); second != "logic-2" {
		t.Fatalf("second = %q, want logic-2", second)
	}
	// A refused add reserves nothing.
	if again := book.Pick("Logic", snapshot); again != "logic-2" {
		t.Fatalf("a slug that was only picked got reserved: %q", again)
	}
	// Once the snapshot has block n1 the reservation goes, even after a
	// rename, so the snapshot alone decides.
	book.Seen(map[string]bool{"n1": true})
	if got := book.Pick("Logic", map[string]bool{"data": true, "renamed": true}); got != "logic" {
		t.Fatalf("after the snapshot caught up: %q", got)
	}
}

func TestBlockRevealBeforeChromeMeasuresOpenSheet(t *testing.T) {
	// The cached free canvas still spans the screen on the opening frame.
	free := camera.Rect{X0: 97, Y0: 64, X1: 1280, Y1: 708}
	sheet := Box{X: 888, Y: 72, W: 384, H: 628}
	view := RevealView(BlockRevealView(1280, 800, 64, sheet), free)
	c := camera.Camera{Zoom: 1}
	size := camera.Point{X: 176, Y: 96}
	at := camera.Point{X: 736, Y: 338}
	got := c.Reveal(at, size, view, 12)
	if got != (camera.Camera{X: -36, Zoom: 1}) {
		t.Fatalf("want only enough pan to clear the right sheet, got %+v", got)
	}
	at.X = 440
	if got := c.Reveal(at, size, view, 12); got != c {
		t.Fatalf("already visible block moved: %+v", got)
	}
}

func TestBlockRevealAboveSettledPhoneSheet(t *testing.T) {
	sheet := Box{X: 4, Y: 208, W: 382, H: 480}
	view := BlockRevealView(390, 844, 88, sheet)
	if view != (camera.Rect{Y0: 88, X1: 390, Y1: 208}) {
		t.Fatalf("phone reveal view: %+v", view)
	}
}

// Issue #126: a reveal asked for a rectangle that a wider toolbar still
// covered, and the block sat under it. A reveal keeps to the free canvas
// too, unless that would leave it too small to hold a block.
func TestRevealViewKeepsToTheFreeCanvas(t *testing.T) {
	free := camera.Rect{X0: 170, Y0: 64, X1: 1048, Y1: 808}
	asked := camera.Rect{X0: 110, Y0: 64, X1: 1048, Y1: 800}
	if got := RevealView(asked, free); got != (camera.Rect{X0: 170, Y0: 64, X1: 1048, Y1: 800}) {
		t.Fatalf("reveal view = %+v", got)
	}
	if got := RevealView(asked, camera.Rect{}); got != asked {
		t.Fatalf("before the chrome measured: %+v", got)
	}
	tiny := camera.Rect{X0: 1000, Y0: 64, X1: 1048, Y1: 808}
	if got := RevealView(asked, tiny); got != asked {
		t.Fatalf("a sliver of free canvas: %+v", got)
	}
}

// Issue #72: the camera fits into the canvas the chrome leaves free.
func TestCanvasViewCutsAwayTheChrome(t *testing.T) {
	// Phone: top bar, prompt bar and bottom toolbar.
	phone := CanvasView(390, 844, []Box{
		{X: 0, Y: 0, W: 390, H: 152},
		{X: 0, Y: 780, W: 390, H: 64},
		{X: 4, Y: 700, W: 382, H: 72},
	})
	if phone != (camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 700}) {
		t.Fatalf("phone view = %+v", phone)
	}
	// Desktop: top bar, left toolbar, prompt bar, open sheet on the right,
	// and boxes that are hidden (zero size).
	desk := CanvasView(1440, 900, []Box{
		{X: 0, Y: 0, W: 1440, H: 64},
		{X: 12, Y: 76, W: 85, H: 360},
		{X: 442, Y: 808, W: 720, H: 92},
		{X: 1048, Y: 72, W: 384, H: 728},
		{},
	})
	if desk != (camera.Rect{X0: 97, Y0: 64, X1: 1048, Y1: 808}) {
		t.Fatalf("desktop view = %+v", desk)
	}
	// A panel that would leave almost no canvas is an overlay: it is ignored.
	covered := CanvasView(390, 844, []Box{
		{X: 0, Y: 0, W: 390, H: 152},
		{X: 4, Y: 160, W: 382, H: 600},
	})
	if covered != (camera.Rect{X0: 0, Y0: 152, X1: 390, Y1: 844}) {
		t.Fatalf("covered view = %+v", covered)
	}
}
