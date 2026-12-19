package form

import "testing"

// Finding 1: the person's own accepted write, shown by a snapshot, becomes what
// the control showed even while they are still in it; a remote value does not.
func TestOwnWriteShownBySnapshotIsAdopted(t *testing.T) {
	cfgA := raw(`{"x":"A"}`)
	cfgAB := raw(`{"x":"AB"}`)
	cfgRemote := raw(`{"x":"R"}`)
	key := "config:/x"

	// The control showed A; the person wrote AB; the snapshot shows AB while the
	// control is focused (and holds ABC): AB is theirs, so editing goes on from it.
	s := Shown{}
	s.Sync(key, StartOf(cfgA, "/x"), true)
	if !s.Adopt(key, StartOf(cfgAB, "/x"), StartOf(cfgAB, "/x")) {
		t.Fatal("own write not adopted")
	}
	start := s.Start(key, "")
	leaf := Leaf{Path: "/x", Start: start, Val: raw(`"ABC"`)}
	if _, changed, _ := leaf.Patch(cfgAB, false); changed {
		t.Fatal("continued typing raised a spurious change")
	}

	// A remote value that is not what was sent: not adopted, so it still asks.
	s = Shown{}
	s.Sync(key, StartOf(cfgA, "/x"), true)
	if s.Adopt(key, StartOf(cfgRemote, "/x"), StartOf(cfgAB, "/x")) {
		t.Fatal("a remote value was adopted")
	}
	leaf = Leaf{Path: "/x", Start: s.Start(key, ""), Val: raw(`"AX"`)}
	if _, changed, _ := leaf.Patch(cfgRemote, false); !changed {
		t.Fatal("a remote change during focus was not noticed")
	}
}

// Finding 2: when a dropped change needs a toast of its own.
func TestNeedsToast(t *testing.T) {
	for _, c := range []struct {
		gone         bool
		shown, block string
		want         bool
	}{
		{true, "A", "A", true},   // the block is gone: the sheet cannot say it
		{true, "", "A", true},    // and nothing is selected
		{false, "A", "A", false}, // an item of the block on screen: the sheet's line is enough
		{false, "B", "A", true},  // another block is on screen
		{false, "", "A", true},   // the inspector is closed
	} {
		if got := NeedsToast(c.gone, c.shown, c.block); got != c.want {
			t.Errorf("NeedsToast(%v,%q,%q) = %v, want %v", c.gone, c.shown, c.block, got, c.want)
		}
	}
}
