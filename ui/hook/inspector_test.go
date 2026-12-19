package hook

import (
	"encoding/json"
	"testing"
)

func TestInspectorControlsShape(t *testing.T) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(New().JSON(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["inspectorOpen"]) != "false" {
		t.Errorf("inspectorOpen = %s, want false", raw["inspectorOpen"])
	}
	// The test hook relies on controls being an array, never null.
	if string(raw["controls"]) != "[]" {
		t.Errorf("controls = %s, want []", raw["controls"])
	}
}

func TestSetInspector(t *testing.T) {
	h := New()
	h.SetInspector(true, []Control{{ID: "sc-inspector-close", X: 1, Y: 2, W: 44, H: 44}})
	s := h.Snapshot()
	if !s.InspectorOpen || len(s.Controls) != 1 || s.Controls[0].W != 44 {
		t.Fatalf("snapshot = %+v", s)
	}
	// The snapshot is a copy: changing it leaves the hook alone.
	s.Controls[0].W = 1
	if h.Snapshot().Controls[0].W != 44 {
		t.Fatal("Snapshot shares the controls slice")
	}
	h.SetInspector(false, nil)
	if s := h.Snapshot(); s.InspectorOpen || s.Controls == nil || len(s.Controls) != 0 {
		t.Fatalf("closed = %+v", s)
	}
}
