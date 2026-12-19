package chromemodel

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/form"
)

func TestM1_11ChromeWritesUseSendTimeRevisionAndOneSlot(t *testing.T) {
	var writer Writer
	revision := int64(3)
	for _, typ := range []string{"node.add", "edge.connect"} {
		build := func(ctx WriteContext) ([]byte, error) {
			if typ == "node.add" {
				return AddChange(ctx.Session, ctx.Key, ctx.Revision, "new-node", Kind{ID: "data", Version: 1}, "data", camera.Point{})
			}
			return form.BuildChange(ctx.Session, ctx.Key, ctx.Revision, form.Op{Type: typ, Args: map[string]any{"from": "a", "to": "b"}})
		}
		if !writer.Begin() || writer.Begin() || !writer.Sending() {
			t.Fatal("did not reserve one chrome write")
		}
		revision += 7 // a newer snapshot was applied after the click, before sending
		status, _, err := writer.Send(func() WriteContext { return WriteContext{Session: "tab", Key: "key", Revision: revision, Ready: true} }, build, func(body []byte) (int, string, error) {
			var got struct {
				BaseRevision int64
				Ops          []struct{ Type string }
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if got.BaseRevision != revision || got.Ops[0].Type != typ {
				t.Fatalf("stale body=%s", body)
			}
			if writer.Begin() {
				t.Fatal("second chrome write began during send")
			}
			return 200, "ok", nil
		})
		if status != 200 || err != nil || !writer.Sending() {
			t.Fatalf("status=%d err=%v", status, err)
		}
		writer.Done()
		if writer.Sending() {
			t.Fatal("slot not released")
		}
	}
	writer.Begin()
	_, _, err := writer.Send(func() WriteContext { return WriteContext{} }, func(WriteContext) ([]byte, error) { t.Fatal("built before snapshot"); return nil, nil }, func([]byte) (int, string, error) { t.Fatal("sent before snapshot"); return 0, "", nil })
	if err == nil {
		t.Fatal("unready context sent")
	}
	writer.Done()
}
