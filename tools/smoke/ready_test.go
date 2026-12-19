package main

import (
	"strings"
	"testing"
)

func intp(n int) *int { return &n }

func TestReady(t *testing.T) {
	base := state{FirstFrameMs: 300, Version: "abc", Live: "open", BlockCount: intp(2), Blocks: make([]blockPos, 2)}
	if !ready(base) {
		t.Fatal("a loaded, live, drawn state must be ready")
	}
	cases := map[string]func(s *state){
		"no first frame":      func(s *state) { s.FirstFrameMs = 0 },
		"no version":          func(s *state) { s.Version = "" },
		"stream connecting":   func(s *state) { s.Live = "connecting" },
		"stream reconnecting": func(s *state) { s.Live = "reconnecting" },
		"blockCount missing":  func(s *state) { s.BlockCount = nil },
		"negative revision":   func(s *state) { s.Revision = -1 },
		"frame behind model":  func(s *state) { s.Blocks = nil },
	}
	for name, mutate := range cases {
		s := base
		mutate(&s)
		if ready(s) {
			t.Errorf("%s: state reported ready", name)
		}
	}
	empty := state{FirstFrameMs: 1, Version: "v", Live: "open", BlockCount: intp(0)}
	if !ready(empty) {
		t.Error("an empty project that is loaded is ready")
	}
}

func TestWaitScriptMirrorsReady(t *testing.T) {
	for _, want := range []string{"live === 'open'", "blockCount", "revision >= 0", "firstFrameMs > 0"} {
		if !strings.Contains(waitForFrame, want) {
			t.Errorf("wait script lacks %q", want)
		}
	}
}

func TestPassLineShowsModel(t *testing.T) {
	st := state{FirstFrameMs: 300, Frames: 2, Version: "abc", Revision: 4, BlockCount: intp(2)}
	line := passLine("desktop 1440x900", st, "shot.png")
	for _, want := range []string{"PASS desktop 1440x900", "blockCount=2", "revision=4", "version=abc", "shot.png"} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q lacks %q", line, want)
		}
	}
}
