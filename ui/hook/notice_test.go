package hook

import (
	"encoding/json"
	"testing"
)

func TestLastNotice(t *testing.T) {
	h := New()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(h.JSON(), &raw); err != nil || string(raw["lastNotice"]) != `""` {
		t.Fatalf("lastNotice = %s (%v), want an empty string", raw["lastNotice"], err)
	}
	h.SetNotice("An unsaved change to Name was dropped because Table 2 was removed.")
	if got := h.Snapshot().LastNotice; got == "" {
		t.Fatal("notice not recorded")
	}
}
