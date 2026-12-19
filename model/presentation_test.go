package model

import (
	"encoding/json"
	"fmt"
	"testing"
)

// TestM1LayoutNeverChangesSemantics is oracle M1: move 10 blocks, and the
// semantic hash is unchanged with no new revision, plan or generation.
// Ink and notes follow the same rule.
func TestM1LayoutNeverChangesSemantics(t *testing.T) {
	f := newFixture(t)
	var ops []Op
	for i := 1; i <= 10; i++ {
		ops = append(ops, NodeAdd{ID: tid(i), Kind: "data", Slug: fmt.Sprintf("b%d", i), Config: json.RawMessage(`{"n":1}`)})
	}
	f.apply(user, 0, ops...)
	rev, hash := f.head(), f.hash()
	before, err := f.Snapshot(bg, f.project)
	if err != nil {
		t.Fatal(err)
	}
	opsBefore := countRows(t, f, `SELECT COUNT(*) FROM op`)

	// Move 10 blocks, in one change.
	var moves []Op
	for i := 1; i <= 10; i++ {
		moves = append(moves, LayoutSet{NodeID: tid(i), X: float64(i * 10), Y: float64(i * 5), W: 120, H: 60})
	}
	r := f.apply(user, rev, moves...)
	if r.Revision != rev || f.head() != rev {
		t.Fatalf("moving blocks changed the revision: result %d, head %d, was %d", r.Revision, f.head(), rev)
	}
	// Move each again, one change at a time, and collapse one.
	for i := 1; i <= 10; i++ {
		f.apply(user, rev, LayoutSet{NodeID: tid(i), X: float64(i), Y: 0, W: 100, H: 50, Collapsed: i == 3})
	}
	// Ink and a note.
	ink := f.apply(user, rev, InkAdd{Strokes: json.RawMessage(`[[0,0],[9,9]]`)})
	f.apply(user, rev, InkRemove{ID: ink.IDs[0]})
	f.apply(agentA, rev, NoteAdd{NodeID: tid(1), Body: "context"})

	if f.head() != rev {
		t.Fatalf("head = %d, want %d", f.head(), rev)
	}
	if f.hash() != hash {
		t.Fatal("semantic hash changed")
	}
	after, _ := f.Snapshot(bg, f.project)
	b1, _ := json.Marshal(before)
	b2, _ := json.Marshal(after)
	if string(b1) != string(b2) {
		t.Fatalf("snapshot changed:\n%s\n%s", b1, b2)
	}
	if g := countRows(t, f, `SELECT COUNT(*) FROM generation`); g != 0 {
		t.Fatalf("%d generations", g)
	}
	// The presentation did land.
	ls, _ := f.Layouts(bg, f.project)
	if len(ls) != 10 || ls[2].NodeID != tid(3) || !ls[2].Collapsed || ls[0].X != 1 {
		t.Fatalf("layouts = %+v", ls)
	}
	// And it is logged, at the unchanged revision, for the timeline.
	recs, _ := f.Timeline(bg, f.project, 0, 1000)
	if len(recs) != int(opsBefore)+10+10+3 {
		t.Fatalf("op rows = %d", len(recs))
	}
	for _, rec := range recs[opsBefore:] {
		if rec.ResultRevision != rev {
			t.Fatalf("%s recorded revision %d, want %d", rec.Type, rec.ResultRevision, rev)
		}
	}

	// A semantic edit does change the hash and the revision, so the checks
	// above are not vacuous.
	f.apply(user, rev, NodeSetIntent{ID: tid(1), Text: "now semantic"})
	if f.head() != rev+1 || f.hash() == hash {
		t.Fatalf("intent edit: head %d, hash unchanged = %v", f.head(), f.hash() == hash)
	}
}

func TestM1PresentationOpsIgnoreTheBaseRevision(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "data", Slug: "a"})
	f.apply(user, 1, NodeSetIntent{ID: tid(1), Text: "x"})
	f.apply(user, 2, NodeSetIntent{ID: tid(1), Text: "y"})
	// Last writer wins for layout: a stale base is fine.
	f.apply(user, 0, LayoutSet{NodeID: tid(1), X: 5})
	f.apply(agentA, 1, LayoutSet{NodeID: tid(1), X: 6})
	ls, _ := f.Layouts(bg, f.project)
	if len(ls) != 1 || ls[0].X != 6 {
		t.Fatalf("layouts = %+v", ls)
	}
	if f.head() != 3 {
		t.Fatalf("head = %d", f.head())
	}
}

func TestM1MixedChangeIsOneRevision(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "data", Slug: "a"})
	r := f.apply(user, 1,
		LayoutSet{NodeID: tid(1), X: 1},
		NodeSetIntent{ID: tid(1), Text: "x"},
		NoteAdd{NodeID: tid(1), Body: "n"},
	)
	if r.Revision != 2 || f.head() != 2 {
		t.Fatalf("revision = %d", r.Revision)
	}
}

func countRows(t *testing.T, f *fixture, q string) int64 {
	t.Helper()
	var n int64
	if err := f.db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
