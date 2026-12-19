package hook

import (
	"encoding/json"
	"testing"
)

func TestM1_11ChromeStateAndControlsSurviveInspectorPublish(t *testing.T) {
	h := New()
	h.SetChrome(true, "connect", []Control{{ID: "sc-timeline-toggle", W: 44, H: 44}})
	h.SetInspector(true, []Control{{ID: "sc-inspector-close", W: 44, H: 44}})
	var s struct {
		TimelineOpen bool      `json:"timelineOpen"`
		ToolMode     string    `json:"toolMode"`
		Controls     []Control `json:"controls"`
	}
	if err := json.Unmarshal(h.JSON(), &s); err != nil {
		t.Fatal(err)
	}
	if !s.TimelineOpen || s.ToolMode != "connect" || len(s.Controls) != 2 {
		t.Fatalf("snapshot=%s", h.JSON())
	}
	h.SetInspector(false, nil)
	if len(h.Snapshot().Controls) != 1 {
		t.Fatal("inspector erased chrome controls")
	}
}

func TestM1_11FreshChromeRectWinsOverInspectorCopy(t *testing.T) {
	h := New()
	h.SetInspector(true, []Control{{ID: "sc-feedback", Y: 37, W: 44, H: 44}})
	h.SetChrome(false, "select", []Control{{ID: "sc-feedback", Y: 11, W: 44, H: 44}})
	s := h.Snapshot()
	if len(s.Controls) != 1 || s.Controls[0].Y != 11 {
		t.Fatalf("stale chrome rectangle: %+v", s.Controls)
	}
}
