package chromemodel

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/scene"
)

func TestM1_11LayoutClearsNavigation(t *testing.T) {
	for _, w := range []float64{390, 1280, 1440} {
		l := LayoutFor(w, 844)
		if l.Phone != (w == 390) || l.Top < 44 || l.ToolSize < 44 {
			t.Fatalf("layout=%+v", l)
		}
		if l.Phone && (l.SheetBottom < l.ToolbarHeight || l.SheetTop < l.Top) {
			t.Fatalf("sheet overlaps chrome: %+v", l)
		}
	}
}
func TestM1_11TimelinePagesNewestFirstAndDeduplicates(t *testing.T) {
	var p Timeline
	p.Open(true)
	req, _ := p.Request(false)
	if err := p.Loaded(req, Page{Items: []Entry{{ID: 2, Type: "node.add"}, {ID: 3, Type: "note.add"}}, Next: 2, More: true}); err != nil {
		t.Fatal(err)
	}
	if p.Before != 2 {
		t.Fatal(p.Before)
	}
	req, _ = p.Request(true)
	if err := p.Loaded(req, Page{Items: []Entry{{ID: 1}, {ID: 2}}, Next: 1}); err != nil {
		t.Fatal(err)
	}
	got := p.Latest(2)
	if len(got) != 2 || got[0].ID != 3 || got[1].ID != 2 || len(p.Items) != 3 {
		t.Fatalf("entries=%+v", p.Items)
	}
	req, _ = p.Request(false)
	if err := p.Loaded(req, Page{Next: 0, More: true}); err == nil {
		t.Fatal("nonadvancing page accepted")
	}
}
func TestM1_11AttributionTimeAndTargets(t *testing.T) {
	if ActorLabel(Actor{Type: "agent", ID: "helper", Session: "run-2"}, "tab") != "helper · run-2" {
		t.Fatal("missing agent/session")
	}
	for typ, want := range map[string]string{"user": "you", "llm": "llm", "system": "system"} {
		if ActorLabel(Actor{Type: typ, Session: "tab"}, "tab") != want {
			t.Fatal(typ)
		}
	}
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for seconds, want := range map[int]string{0: "just now", 65: "1m ago", 7200: "2h ago", 86400: "1d ago"} {
		if got := RelativeTime(now.Add(-time.Duration(seconds)*time.Second).Format(time.RFC3339), now); got != want {
			t.Fatalf("time=%s want %s", got, want)
		}
	}
	e := Entry{Type: "layout.set", Target: "b", Args: json.RawMessage(`{"node":"b"}`)}
	if e.BlockID() != "b" || e.Summary() != "moved a block" {
		t.Fatal(e)
	}
	if (Entry{Type: "ink.add", Target: "ink"}).BlockID() != "" {
		t.Fatal("ink treated as block")
	}
}
func TestM1_11BadgesRefreshAndExpire(t *testing.T) {
	now := time.Unix(100, 0)
	b := Badges{}
	b.Touch("a", Actor{Type: "user"}, now)
	if len(b.Active(now)) != 0 {
		t.Fatal("user has editing badge")
	}
	b.Touch("a", Actor{Type: "agent", ID: "helper", Session: "s"}, now)
	b.Touch("a", Actor{Type: "agent", ID: "helper", Session: "s"}, now.Add(4*time.Second))
	if len(b.Active(now.Add(6*time.Second))) != 1 || len(b.Active(now.Add(10*time.Second))) != 0 {
		t.Fatal("badge expiry did not refresh")
	}
}
func TestM1_11ToolsAndConnectDrag(t *testing.T) {
	s := &scene.Scene{Cam: camera.New(), Blocks: []*scene.Block{{ID: "a", X: 0, Y: 0, W: 100, H: 100}, {ID: "b", X: 200, Y: 0, W: 100, H: 100}}}
	var tools Tools
	if tools.Mode() != Select || tools.Set("unknown") {
		t.Fatal("invalid default/mode")
	}
	tools.Set(Hand)
	tools.Input(s, "pointerdown", 1, camera.Point{X: 20, Y: 20})
	tools.Input(s, "pointermove", 1, camera.Point{X: 50, Y: 20})
	tools.Input(s, "pointerup", 1, camera.Point{X: 50, Y: 20})
	if s.Cam.X != 30 || s.Block("a").X != 0 || len(s.TakeDrops()) != 0 {
		t.Fatal("hand moved block")
	}
	tools.Set(Connect)
	tools.Input(s, "pointerdown", 2, camera.Point{X: 50, Y: 20})
	pair := tools.Input(s, "pointerup", 2, camera.Point{X: 250, Y: 20})
	if pair.From != "a" || pair.To != "b" {
		t.Fatalf("pair=%+v", pair)
	}
	tools.Input(s, "pointerdown", 3, camera.Point{X: 50, Y: 20})
	tools.Input(s, "pointercancel", 3, camera.Point{})
	if pair := tools.Input(s, "pointerup", 3, camera.Point{X: 250, Y: 20}); pair.From != "" {
		t.Fatal("cancelled connection submitted")
	}
}
func TestM1_11ConnectChoicesAndServerReason(t *testing.T) {
	a := Kind{Ports: []Port{{ID: "read", Capability: "data", Direction: "consume"}, {ID: "invoke", Capability: "invoke", Direction: "provide"}}}
	b := Kind{Ports: []Port{{ID: "data", Capability: "data", Direction: "provide"}}}
	pairs := Connections(a, b)
	if len(pairs) != 1 || pairs[0].FromPort != "read" || pairs[0].ToPort != "data" {
		t.Fatal(pairs)
	}
	if got := ConnectReason(400, `{"error":"Cannot connect: table missing."}`); got != "Cannot connect: table missing." {
		t.Fatal(got)
	}
	if got := ConnectReason(0, ""); got == "" {
		t.Fatal("missing fallback")
	}
}
func TestM1_11AddUsesUserAndAtomicCentreLayout(t *testing.T) {
	body, err := AddChange("tab", "key", 7, "01ARZ3NDEKTSV4RRFFQ69G5FAV", Kind{ID: "data", DisplayName: "Data", Version: 1}, "data", camera.Point{X: 412, Y: 252})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Actor        Actor
		BaseRevision int64
		Ops          []struct {
			Type string
			Args map[string]any
		}
	}
	if err = json.Unmarshal(body, &c); err != nil {
		t.Fatal(err)
	}
	if c.Actor.Type != "user" || c.Actor.Session != "tab" || c.BaseRevision != 7 || len(c.Ops) != 2 || c.Ops[0].Type != "node.add" || c.Ops[1].Type != "layout.set" || c.Ops[1].Args["x"] != float64(412) || c.Ops[1].Args["node"] != c.Ops[0].Args["id"] {
		t.Fatalf("change=%s", body)
	}
}

func TestM1_11ResolveNoteEdgeAndChildToCanvasBlock(t *testing.T) {
	var r Targets
	r.Snapshot([]byte(`{"nodes":[{"id":"root"},{"id":"child","parent":"root"}],"edges":[{"id":"edge","from":"child"}],"notes":{"child":[{"id":"note"}]}}`))
	for _, e := range []Entry{{Type: "note.resolve", Target: "note"}, {Type: "edge.configure", Target: "edge"}, {Type: "field.reset", Args: json.RawMessage(`{"owner":"edge"}`)}, {Type: "node.configure", Target: "child"}} {
		if id := r.Block(e); id != "root" {
			t.Fatalf("entry=%+v block=%s", e, id)
		}
	}
	r.Snapshot([]byte(`{"nodes":[{"id":"root"}],"edges":[],"notes":{}}`))
	if id := r.Block(Entry{Type: "edge.disconnect", Target: "edge"}); id != "root" {
		t.Fatalf("deleted edge owner lost: %s", id)
	}
	r.Observe(Entry{Type: "note.add", Target: "new-note", Args: json.RawMessage(`{"node":"root"}`)})
	if id := r.Block(Entry{Type: "note.resolve", Target: "new-note"}); id != "root" {
		t.Fatal(id)
	}
}

func TestM1_11InvalidBlockPairStillAttemptsServerValidation(t *testing.T) {
	a := Kind{Ports: []Port{{ID: "http", Capability: "http", Direction: "provide"}, {ID: "data", Capability: "data", Direction: "consume"}}}
	b := Kind{Ports: []Port{{ID: "invoke", Capability: "invoke", Direction: "provide"}}}
	pairs := Connections(a, b)
	if len(pairs) != 1 || pairs[0].FromPort != "data" || pairs[0].ToPort != "invoke" {
		t.Fatalf("invalid drag needs one deterministic attempt for the server's reason: %+v", pairs)
	}
}

func TestM1_11ShortViewportSheetFitsBetweenTopAndToolbar(t *testing.T) {
	l := LayoutFor(390, 400)
	// 400 - top bar sheet offset (96) - toolbar sheet gap (72) - 8.
	if l.Top != 88 || l.SheetMax != 224 || l.SheetTop+l.SheetMax+l.SheetBottom > 400 {
		t.Fatalf("short phone sheet collides: %+v", l)
	}
}

// Issue #90: on a portrait tablet the top bar wraps to two rows (114 CSS px),
// so the toolbar, sheets and panels follow its measured height instead of a
// fixed 64 px.
func TestM1_11MeasuredTopBarPushesChromeBelowIt(t *testing.T) {
	l := MeasuredLayout(1251, 2002, 113.4)
	if l.Top != 114 || l.SheetTop < l.Top+8 || l.SheetTop+l.SheetMax+l.SheetBottom > 2002 {
		t.Fatalf("portrait tablet layout ignores the wrapped top bar: %+v", l)
	}
	if got, want := MeasuredLayout(1440, 900, 0), LayoutFor(1440, 900); got != want {
		t.Fatalf("unmeasured layout=%+v want the default %+v", got, want)
	}
	if got := MeasuredLayout(1440, 900, 64); got.Top != 64 || got.SheetTop != 72 {
		t.Fatalf("one-row top bar moved the chrome: %+v", got)
	}
	// A phone top bar that needs a fourth row pushes the panels down too.
	if p := MeasuredLayout(390, 844, 200); !p.Phone || p.Top != 200 || p.SheetTop != 208 {
		t.Fatalf("phone layout ignores the measured top bar: %+v", p)
	}
}

// A left panel and the right sheet sit side by side only when both fit;
// otherwise opening a panel closes the sheet, as on a phone.
func TestM1_11PanelAndSheetShareTheWidthOnlyWhenBothFit(t *testing.T) {
	for w, crowded := range map[float64]bool{390: true, 600: true, 768: true, 844: true, 919: true, 920: false, 1251: false, 1440: false} {
		if got := LayoutFor(w, 900).Crowded; got != crowded {
			t.Fatalf("width %v crowded=%v want %v", w, got, crowded)
		}
	}
}

// Issue #90: panels stop above the highest footer element (the prompt bar, or
// the build label when there is no bar), measured, not assumed.
func TestM1_11FooterRoomClearsTheMeasuredFooter(t *testing.T) {
	if got := FooterRoom(2002, 16, 1910.4); got != 100 {
		t.Fatalf("room above the prompt bar=%v want 100", got)
	}
	if got := FooterRoom(2002, 16, 1973.6, 1910.4); got != 100 {
		t.Fatalf("room above the highest footer=%v want 100", got)
	}
	if got := FooterRoom(900, 16); got != 16 {
		t.Fatalf("room without a footer=%v want the fallback 16", got)
	}
}

// Review of #90, finding 1: with the soft keyboard up the measured prompt bar
// already sits above the keyboard, so the room for a phone sheet comes from
// the header and the bar top alone (one coordinate system), never from the
// visual viewport height minus the bar's distance from the bottom.
func TestM1_11PhoneSheetRoomWithKeyboardStaysPositive(t *testing.T) {
	l := MeasuredLayout(390, 844, 152)
	top := l.TopEdge(0)
	// 344 px keyboard: the bar (84 px) sits at 844-344-72-84 = 344.
	barTop := 344.0
	room := Room(top, barTop)
	if room <= 0 {
		t.Fatalf("sheet room=%v with the keyboard up", room)
	}
	// A sheet with its bottom 8 px above the bar and this max height starts
	// 8 px below the header.
	if sheetTop := barTop - 8 - room; sheetTop < top+8 {
		t.Fatalf("sheet top %v under the header bottom %v", sheetTop, top)
	}
	if Room(300, 200) != 0 {
		t.Fatal("negative room")
	}
}

// Review of #90, finding 2: at 601x390 the prompt bar wraps to 128 px; its
// result panel must stop below the measured header (114 px), not at a fixed
// share of the viewport.
func TestM1_11PromptResultStaysBelowTheHeaderInLandscape(t *testing.T) {
	l := MeasuredLayout(601, 390, 114)
	top := l.TopEdge(0)
	barTop := 390 - 12 - 128.0
	room := Room(top, barTop)
	if resultTop := barTop - 8 - min(.46*390, 420, room); resultTop < 114+8 {
		t.Fatalf("result top %v reaches the header (room %v)", resultTop, room)
	}
}

// Review of #90, finding 5: a notice that reaches into the sheet's column
// pushes the sheet (and the panels) below it; one that stays clear of it moves
// nothing.
func TestM1_11NoticesKeepTheirOwnRegionAboveTheSheet(t *testing.T) {
	if got := MeasuredLayout(768, 1024, 64).SheetLeft(768); got != 376 {
		t.Fatalf("sheet left at 768=%v want 376", got)
	}
	base := MeasuredLayout(768, 1024, 64)
	l := base.BelowNotices(768, 1024, 0, false, []Box{{X: 104, Y: 72, W: 406, H: 60}})
	if l.SheetTop != 140 || l.TopEdge(0) != 132 || l.SheetTop+l.SheetMax+l.SheetBottom > 1024-8 {
		t.Fatalf("sheet under the notice: %+v", l)
	}
	wide := MeasuredLayout(1440, 900, 64)
	if got := wide.BelowNotices(1440, 900, 0, false, []Box{{X: 104, Y: 72, W: 520, H: 60}}); got != wide {
		t.Fatalf("a notice clear of the sheet moved it: %+v", got)
	}
	if got := base.BelowNotices(768, 1024, 0, false, []Box{{X: 104, Y: 72, W: 406, H: 0}}); got != base {
		t.Fatalf("a hidden notice moved the sheet: %+v", got)
	}
	// The safe-area inset (the header's top) is not counted twice.
	if got := base.BelowNotices(768, 1024, 20, false, []Box{{X: 104, Y: 92, W: 406, H: 60}}); got.SheetTop != 140 || got.TopEdge(20) != 152 {
		t.Fatalf("inset counted twice: %+v", got)
	}
}

// Review of #90, round 2, finding 4: an open left panel's column counts too,
// on a desktop (the notice starts at 104, the panel at 100) and on a phone
// (the panel spans the width).
func TestM1_11NoticesClearTheOpenPanelColumn(t *testing.T) {
	wide := MeasuredLayout(1440, 900, 64)
	notice := []Box{{X: 104, Y: 72, W: 520, H: 44}}
	if got := wide.BelowNotices(1440, 900, 0, true, notice); got.SheetTop != 124 {
		t.Fatalf("panel under the notice: %+v", got)
	}
	if got := wide.BelowNotices(1440, 900, 0, false, notice); got != wide {
		t.Fatalf("closed panel moved the sheet: %+v", got)
	}
	phone := MeasuredLayout(390, 844, 154)
	if got := phone.BelowNotices(390, 844, 0, true, []Box{{X: 8, Y: 162, W: 374, H: 60}}); got.SheetTop != 230 {
		t.Fatalf("phone panel under the notice: %+v", got)
	}
}

// Review of #90, round 2, findings 1 and 6: one Crowded rule covers the left
// panels, the sheet and the prompt result. Wherever it says "not crowded", a
// panel, the sheet and a narrowed prompt bar all fit side by side; a wider
// short-screen toolbar moves the left regions and the rule with it.
func TestM1_11CrowdedCoversPanelsSheetAndPromptResult(t *testing.T) {
	for w := 390.0; w <= 2400; w++ {
		for _, toolbar := range []float64{96.875, 247, 400} {
			l := MeasuredLayout(w, 900, 64).BesideToolbar(toolbar)
			panels := l.Left + 320 + 8 + 384 + 8
			prompt := l.PromptLeft + 340 + 404
			if !l.Crowded && (w < panels || w < prompt) {
				t.Fatalf("width %v toolbar %v: not crowded but panel needs %v, prompt %v (%+v)", w, toolbar, panels, prompt, l)
			}
			if l.Left < toolbar+3 || l.PromptLeft < l.Left+8 && l.PromptLeft != 176 {
				t.Fatalf("left regions over the toolbar: %+v", l)
			}
		}
	}
	if l := LayoutFor(1440, 900); l.Left != 100 || l.PromptLeft != 176 {
		t.Fatalf("default left regions moved: %+v", l)
	}
	if got, want := MeasuredLayout(1440, 900, 64).BesideToolbar(96.875), MeasuredLayout(1440, 900, 64); got != want {
		t.Fatalf("one-column toolbar moved the left regions: %+v", got)
	}
	short := MeasuredLayout(601, 390, 166).BesideToolbar(247)
	if short.Left != 250 || short.PromptLeft != 258 || !short.Crowded {
		t.Fatalf("three-column toolbar at 601x390: %+v", short)
	}
	// The sheet narrows rather than cover a wide toolbar.
	if got := short.SheetLeft(601); got < short.Left || got != 258 {
		t.Fatalf("sheet left %v over the toolbar (left regions from %v)", got, short.Left)
	}
}

// Review of #90, round 4, finding 1: the whole phone pipeline with the
// keyboard up (top bar 154 px, keyboard 344 px, bar 76 px at y=352, a toast
// under the top bar) keeps the sheet between the top edge and the bar.
func TestM1_11PhoneKeyboardSheetEndsAboveTheBar(t *testing.T) {
	const height, barTop = 844.0, 352.0
	for _, notices := range [][]Box{nil, {{X: 8, Y: 162, W: 300, H: 40}}} {
		l := MeasuredLayout(390, height, 154).BelowNotices(390, height, 0, false, notices)
		top := l.TopEdge(0)
		pbar := FooterRoom(height, 80, barTop)
		bottom := height - pbar // the sheet's bottom edge (bottom: --sc-pbar)
		room := Room(top, height-pbar+8)
		if bottom > barTop-8 {
			t.Fatalf("sheet bottom %v reaches the bar at %v", bottom, barTop)
		}
		if bottom-room < top+8 {
			t.Fatalf("sheet top %v under the top edge %v (notices %v)", bottom-room, top, notices)
		}
	}
}

// Review of #90, round 4, finding 2: which regions may be open together.
// Panels are one at a time and never share space with the prompt result; the
// sheet sits beside a panel or the result only where the layout is not
// crowded.
func TestM1_11RegionsThatShareTheScreen(t *testing.T) {
	regions := []Region{SheetRegion, PanelRegion, ResultRegion}
	for _, w := range []float64{390, 601, 768, 919} {
		l := LayoutFor(w, 844)
		for _, a := range regions {
			for _, b := range regions {
				if (a != b || a == PanelRegion) && !l.Exclusive(a, b) {
					t.Fatalf("width %v: %v and %v open together", w, a, b)
				}
			}
		}
	}
	wide := LayoutFor(1440, 900)
	for _, c := range []struct {
		a, b Region
		want bool
	}{
		{SheetRegion, PanelRegion, false},
		{SheetRegion, ResultRegion, false},
		{PanelRegion, ResultRegion, true},
		{ResultRegion, PanelRegion, true},
		{PanelRegion, PanelRegion, true},
		{SheetRegion, SheetRegion, false},
	} {
		if got := wide.Exclusive(c.a, c.b); got != c.want {
			t.Fatalf("1440: %v with %v exclusive=%v want %v", c.a, c.b, got, c.want)
		}
	}
}
