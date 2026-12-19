package hook

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/ui/scene"
)

func TestInitialSnapshotShape(t *testing.T) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(New().JSON(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"firstFrameMs", "frames", "version", "blocks", "camera", "pointerTypes", "errors"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("snapshot lacks %q: %s", k, New().JSON())
		}
	}
	// The test hook relies on these being arrays, never null.
	for _, k := range []string{"blocks", "pointerTypes", "errors"} {
		if string(raw[k]) != "[]" {
			t.Errorf("%s = %s, want []", k, raw[k])
		}
	}
	if string(raw["firstFrameMs"]) != "null" {
		t.Errorf("firstFrameMs = %s, want null before the first frame", raw["firstFrameMs"])
	}
}

func TestFrameDone(t *testing.T) {
	h := New()
	s := scene.Hello()
	if first := h.FrameDone(123.4, s); !first {
		t.Fatal("first FrameDone should report first=true")
	}
	if first := h.FrameDone(200, s); first {
		t.Fatal("second FrameDone reported first=true")
	}
	snap := h.Snapshot()
	if snap.FirstFrameMs == nil || *snap.FirstFrameMs != 123.4 {
		t.Fatalf("firstFrameMs = %v, want 123.4 (must not be overwritten)", snap.FirstFrameMs)
	}
	if snap.Frames != 2 {
		t.Fatalf("frames = %d", snap.Frames)
	}
	if len(snap.Blocks) != len(s.Blocks) || snap.Blocks[0].ID != s.Blocks[0].ID || snap.Blocks[0].X != s.Blocks[0].X {
		t.Fatalf("blocks = %+v", snap.Blocks)
	}
	if snap.Camera.Zoom != s.Cam.Zoom {
		t.Fatalf("camera = %+v", snap.Camera)
	}
}

func TestPointerTypes(t *testing.T) {
	h := New()
	h.NotePointer("mouse", 0)
	h.NotePointer("touch", 0.5)
	h.NotePointer("mouse", 0)
	h.NotePointer("", 0.9)
	h.NotePointer("pen", 0.73)
	snap := h.Snapshot()
	want := []string{"mouse", "touch", "pen"}
	if len(snap.PointerTypes) != 3 {
		t.Fatalf("pointerTypes = %v, want %v", snap.PointerTypes, want)
	}
	for i := range want {
		if snap.PointerTypes[i] != want[i] {
			t.Fatalf("pointerTypes = %v, want %v", snap.PointerTypes, want)
		}
	}
	if snap.LastPressure != 0.73 || snap.LastPointerType != "pen" {
		t.Fatalf("last pressure/type = %v/%q", snap.LastPressure, snap.LastPointerType)
	}
}

func TestPointerTypesAreBounded(t *testing.T) {
	h := New()
	for i := 0; i < 100; i++ {
		h.NotePointer(string(rune('a'+i%26))+string(rune('a'+i/26)), 0)
	}
	if n := len(h.Snapshot().PointerTypes); n > 8 {
		t.Fatalf("%d pointer types kept", n)
	}
}

func TestErrorsAreBoundedAndCopied(t *testing.T) {
	h := New()
	for i := 0; i < 500; i++ {
		h.AddError("boom")
	}
	snap := h.Snapshot()
	if len(snap.Errors) == 0 || len(snap.Errors) > 50 {
		t.Fatalf("%d errors kept", len(snap.Errors))
	}
	snap.Errors[0] = "changed"
	if h.Snapshot().Errors[0] != "boom" {
		t.Fatal("Snapshot shares its slice with the recorder")
	}
}

func TestVersion(t *testing.T) {
	h := New()
	h.SetVersion("abc123")
	if h.Snapshot().Version != "abc123" {
		t.Fatal("version not recorded")
	}
}
