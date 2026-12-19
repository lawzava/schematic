package hook

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/ui/scene"
)

func TestModelState(t *testing.T) {
	h := New()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(h.JSON(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"revision", "seq", "blockCount", "edgeCount", "selected", "live", "clean"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("snapshot lacks %q: %s", k, h.JSON())
		}
	}
	if string(raw["selected"]) != `""` {
		t.Errorf("selected = %s, want the empty string", raw["selected"])
	}
	h.SetModel(7, 31, 2, 1)
	h.SetLive("open")
	h.SetClean(true)
	s := h.Snapshot()
	if s.Revision != 7 || s.Seq != 31 || s.BlockCount != 2 || s.EdgeCount != 1 || s.Live != "open" || !s.Clean {
		t.Fatalf("snapshot = %+v", s)
	}
}

func TestFrameDoneRecordsSelection(t *testing.T) {
	h := New()
	s := scene.Hello()
	s.Select("data")
	h.FrameDone(1, s)
	if got := h.Snapshot().Selected; got != "data" {
		t.Fatalf("selected = %q", got)
	}
	s.Select("")
	h.FrameDone(2, s)
	if got := h.Snapshot().Selected; got != "" {
		t.Fatalf("selected = %q", got)
	}
}
