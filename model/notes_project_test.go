package model

import "testing"

func TestNotesForProjectReadsEveryNodeInOrder(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0,
		NodeAdd{ID: tid(1), Kind: "data", Slug: "a"},
		NodeAdd{ID: tid(2), Kind: "data", Slug: "b"},
		NodeAdd{ID: tid(3), Kind: "data", Slug: "c"},
	)
	// Interleave writes so node order and thread order are both observable.
	f.apply(user, 1, NoteAdd{NodeID: tid(2), Body: "b1"})
	f.apply(agentA, 1, NoteAdd{NodeID: tid(1), Body: "a1"})
	f.apply(user, 1, NoteAdd{NodeID: tid(2), Body: "b2"})
	f.apply(user, 1, NoteAdd{NodeID: tid(1), Body: "a2"})

	other, err := f.CreateProject(bg, "other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Apply(bg, Change{ProjectID: other.ID, IdempotencyKey: "other", Actor: user, Ops: []Op{
		NodeAdd{ID: tid(50), Kind: "data", Slug: "z"},
		NoteAdd{NodeID: tid(50), Body: "elsewhere"},
	}}); err != nil {
		t.Fatal(err)
	}

	notes, err := f.NotesForProject(bg, f.project)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range notes {
		got = append(got, n.NodeID[len(n.NodeID)-1:]+":"+n.Body)
	}
	want := []string{"1:a1", "1:a2", "2:b1", "2:b2"}
	if len(got) != len(want) {
		t.Fatalf("notes=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("notes=%v want=%v", got, want)
		}
	}
	if notes[0].Actor != agentA || notes[1].Actor != user {
		t.Fatalf("actors not preserved: %+v", notes[:2])
	}
	// The per-node read agrees with the project-wide read.
	one, err := f.Notes(bg, tid(2))
	if err != nil || len(one) != 2 || one[0] != notes[2] || one[1] != notes[3] {
		t.Fatalf("per-node=%+v project=%+v err=%v", one, notes, err)
	}
	if empty, err := f.NotesForProject(bg, "missing"); err != nil || len(empty) != 0 {
		t.Fatalf("unknown project: %v %v", empty, err)
	}
}
