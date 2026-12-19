package model

import (
	"encoding/json"
	"testing"
)

// Pin the disjoint touch contract that permits the chrome's independent
// sender, in both arrival orders and with deliberately stale base revisions.
func TestM1_11FreshChromeIDsDoNotConflictWithExistingFieldsOrPresentation(t *testing.T) {
	for _, chromeFirst := range []bool{false, true} {
		t.Run(map[bool]string{true: "chrome-first", false: "inspector-first"}[chromeFirst], func(t *testing.T) {
			f := newFixture(t)
			f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "frontend", Slug: "web"}, NodeAdd{ID: tid(2), Kind: "data", Slug: "db"}, EdgeConnect{ID: tid(3), From: tid(1), FromPort: "data", To: tid(2), ToPort: "data-api"})
			base := f.head()
			chrome := func() {
				f.apply(user, base, NodeAdd{ID: tid(4), Kind: "data", Slug: "new"}, LayoutSet{NodeID: tid(4), W: 176, H: 104})
				// Blank ID exercises server-generated fresh edge touches too.
				f.apply(user, base, EdgeConnect{From: tid(1), FromPort: "another", To: tid(2), ToPort: "another-api"})
			}
			existing := func() {
				f.apply(user, base, NodeRename{ID: tid(1), Slug: "renamed"}, NodeSetIntent{ID: tid(2), Text: "reason"}, NodeConfigure{ID: tid(2), Patch: json.RawMessage(`{"size":2}`)}, EdgeConfigure{ID: tid(3), Patch: json.RawMessage(`{"mode":"read"}`)})
				f.apply(user, base, LayoutSet{NodeID: tid(1), X: 20, W: 176, H: 104}, InkAdd{Strokes: json.RawMessage(`[[0,0],[9,9]]`)})
			}
			if chromeFirst {
				chrome()
				existing()
			} else {
				existing()
				chrome()
			}
			snap, err := f.Snapshot(bg, f.project)
			if err != nil || len(snap.Nodes) != 3 || len(snap.Edges) != 2 {
				t.Fatalf("snapshot=%+v err=%v", snap, err)
			}
			ink, err := f.Ink(bg, f.project)
			if err != nil || len(ink) != 1 {
				t.Fatalf("ink=%+v err=%v", ink, err)
			}
		})
	}
}
