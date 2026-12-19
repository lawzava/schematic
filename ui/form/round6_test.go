package form

import "testing"

// Finding 1: the start of an edit is what the control showed, not what the
// server has now. The control shows A; a snapshot brings B while the person is
// in the control (so the control still shows A); they type: the start is A, so
// at send time B is a change to ask about.
func TestStartIsWhatTheControlShowed(t *testing.T) {
	cfgA := raw(`{"x":"A"}`)
	cfgB := raw(`{"x":"B"}`)
	shown := Shown{}
	shown.Sync("config:/x", StartOf(cfgA, "/x"), true)  // the control is set from snapshot A
	shown.Sync("config:/x", StartOf(cfgB, "/x"), false) // snapshot B arrives; the control is focused and keeps A

	start := shown.Start("config:/x", StartOf(cfgB, "/x"))
	if start != StartOf(cfgA, "/x") {
		t.Fatalf("start = %q, want the fingerprint of A", start)
	}
	leaf := Leaf{Path: "/x", Start: start, Val: raw(`"AX"`)}
	patch, changed, err := leaf.Patch(cfgB, false)
	if err != nil || !changed || patch != nil {
		t.Fatalf("patch=%s changed=%v err=%v: B must be asked about, not overwritten", patch, changed, err)
	}
	if got := NowText(&Field{Kind: String}, cfgB, "/x"); got != "B" {
		t.Fatalf("now = %q", got)
	}
	// Once the control follows the snapshot, the start follows too.
	shown.Sync("config:/x", StartOf(cfgB, "/x"), true)
	if shown.Start("config:/x", "") != StartOf(cfgB, "/x") {
		t.Fatal("start did not follow the control")
	}
	// A control never synced falls back to the value given.
	if shown.Start("config:/other", "fallback") != "fallback" {
		t.Fatal("no fallback for an unseen control")
	}
	shown.Forget("config:/x")
	if shown.Start("config:/x", "fb") != "fb" {
		t.Fatal("Forget kept the value")
	}
}

// Finding 2: a map entry queued for the second table is added to that table
// even when the first one is removed before the entry is released.
func TestMapEntryFollowsItsParentById(t *testing.T) {
	before := raw(`{"items":[{"id":"a","env":{}},{"id":"b","env":{}}]}`)
	anchor := Anchor(before, "/items/1/env")
	after := raw(`{"items":[{"id":"b","env":{}}]}`) // a was removed meanwhile
	path, ok := ResolveAnchor(after, anchor)
	if !ok || path != "/items/0/env" {
		t.Fatalf("path = %q %v", path, ok)
	}
	_, patch, err := PatchFor(after, Join(path, "K"), raw(`"v"`), false)
	if err != nil || string(patch) != `{"items":[{"env":{"K":"v"},"id":"b"}]}` {
		t.Fatalf("patch = %s %v", patch, err)
	}
	// The parent itself removed: nothing to add to.
	if _, ok := ResolveAnchor(raw(`{"items":[{"id":"a","env":{}}]}`), anchor); ok {
		t.Fatal("resolved a removed parent")
	}
}

// Finding 3: the one-line notice about a dropped change.
func TestDroppedNotice(t *testing.T) {
	got := DroppedNotice("Name", "Table 2")
	want := "An unsaved change to Name was dropped because Table 2 was removed."
	if got != want {
		t.Fatalf("got %q", got)
	}
}
