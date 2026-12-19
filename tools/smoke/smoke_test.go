package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestViewports(t *testing.T) {
	want := map[string][2]int{"desktop": {1440, 900}, "tablet": {1280, 800}, "phone": {390, 844}}
	if len(viewports) != 3 {
		t.Fatalf("%d viewports", len(viewports))
	}
	for _, v := range viewports {
		w, ok := want[v.Name]
		if !ok || v.W != w[0] || v.H != w[1] {
			t.Errorf("viewport %+v", v)
		}
		if (v.Name == "desktop") == v.Touch {
			t.Errorf("%s: touch = %v", v.Name, v.Touch)
		}
	}
}

func TestPlaywrightConfig(t *testing.T) {
	var cfg struct {
		Browser struct {
			BrowserName    string `json:"browserName"`
			ContextOptions struct {
				Viewport struct{ Width, Height int }
				HasTouch bool `json:"hasTouch"`
				IsMobile bool `json:"isMobile"`
			} `json:"contextOptions"`
		} `json:"browser"`
	}
	b, err := playwrightConfig(viewport{Name: "phone", W: 390, H: 844, Touch: true, DPR: 3})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	co := cfg.Browser.ContextOptions
	if cfg.Browser.BrowserName != "chromium" || co.Viewport.Width != 390 || co.Viewport.Height != 844 || !co.HasTouch {
		t.Fatalf("config = %s", b)
	}
}

func TestErrorCount(t *testing.T) {
	cases := map[string]int{
		"### Result\nTotal messages: 6 (Errors: 0, Warnings: 4)\nReturning 0 messages for level \"error\"": 0,
		"Total messages: 3 (Errors: 2, Warnings: 0)":                                                       2,
	}
	for in, want := range cases {
		got, err := errorCount(in)
		if err != nil || got != want {
			t.Errorf("errorCount(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := errorCount("garbage"); err == nil {
		t.Error("unparseable console output was accepted")
	}
}

func TestParseState(t *testing.T) {
	raw := `"{\"firstFrameMs\":462.3,\"frames\":2,\"version\":\"abc\",\"blocks\":[{\"id\":\"a\",\"x\":1,\"y\":2}],\"camera\":{\"x\":0,\"y\":0,\"zoom\":1},\"pointerTypes\":[],\"errors\":[]}"` + "\n"
	st, err := parseState(raw)
	if err != nil {
		t.Fatal(err)
	}
	if st.FirstFrameMs != 462.3 || st.Version != "abc" || len(st.Blocks) != 1 {
		t.Fatalf("state = %+v", st)
	}
	if _, err := parseState("not json"); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestProblems(t *testing.T) {
	ok := state{FirstFrameMs: 300, Version: "abc", Blocks: make([]blockPos, 5)}
	if p := problems(ok, 0); len(p) != 0 {
		t.Fatalf("healthy state has problems: %v", p)
	}
	bad := state{FirstFrameMs: 0, Version: "unknown", Blocks: nil, Errors: []string{"boom"}}
	p := strings.Join(problems(bad, 2), "; ")
	for _, want := range []string{"first frame", "version", "blocks", "errors", "console"} {
		if !strings.Contains(p, want) {
			t.Errorf("problems %q lack %q", p, want)
		}
	}
}

// Issue #72 oracle: with -fit, every block must lie inside cameraBounds, the
// world rectangle the free canvas shows.
func TestFitProblems(t *testing.T) {
	st := state{
		Blocks:       []blockPos{{ID: "a", X: 40, Y: 40, W: 176, H: 96}, {ID: "b", X: 344, Y: 40, W: 176, H: 96}},
		CameraBounds: &bounds{X: 24, Y: 24, W: 512, H: 400},
	}
	if p := fitProblems(st); len(p) != 0 {
		t.Fatalf("blocks in view reported: %v", p)
	}
	st.CameraBounds.W = 400 // b ends at 520, past 424
	p := strings.Join(fitProblems(st), "; ")
	if !strings.Contains(p, "block b") || strings.Contains(p, "block a") {
		t.Fatalf("problems = %q", p)
	}
	if p := fitProblems(state{Blocks: st.Blocks}); len(p) != 1 || !strings.Contains(p[0], "cameraBounds") {
		t.Fatalf("missing cameraBounds not reported: %v", p)
	}
}

// Judge finding on #101 (U11): on the phone six blocks cannot fit at the
// readable zoom. Then -fit accepts a camera at that zoom that shows at least
// one whole block and no sliver, and still rejects a sliver.
func TestFitProblemsAtReadableZoom(t *testing.T) {
	st := state{
		Blocks: []blockPos{
			{ID: "users", X: 192, Y: 40, W: 176, H: 96},
			{ID: "data", X: 648, Y: 40, W: 176, H: 96},
			{ID: "report", X: 952, Y: 40, W: 176, H: 96},
		},
		Camera:       &cameraPos{Zoom: 0.75},
		CameraBounds: &bounds{X: 176, Y: -100, W: 520, H: 730},
	}
	p := strings.Join(fitProblems(st), "; ")
	if !strings.Contains(p, "block data") || !strings.Contains(p, "sliver") {
		t.Fatalf("a sliver of data at the right edge was not reported: %q", p)
	}
	st.CameraBounds.X = 632 // data whole, report mostly in view
	if p := fitProblems(st); len(p) != 0 {
		t.Fatalf("whole blocks at the readable zoom reported: %v", p)
	}
	st.Camera.Zoom = 1 // above the readable zoom everything must fit
	if p := fitProblems(st); len(p) == 0 {
		t.Fatal("clipped blocks at zoom 1 not reported")
	}
}
