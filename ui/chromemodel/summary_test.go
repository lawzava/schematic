package chromemodel

import "testing"

// The timeline row reads "<actor> <summary>", so the canvas's own deletes and
// edge edits read as sentences (issue #112).
func TestSummaryWordsEdgeAndRemoveOps(t *testing.T) {
	for typ, want := range map[string]string{
		"node.remove":     "removed a block",
		"edge.connect":    "connected two blocks",
		"edge.configure":  "changed a connection's settings",
		"edge.disconnect": "removed a connection",
		"layout.set":      "moved a block",
	} {
		if got := (Entry{Type: typ}).Summary(); got != want {
			t.Errorf("Summary(%s) = %q, want %q", typ, got, want)
		}
	}
}
