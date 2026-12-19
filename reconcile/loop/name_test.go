package loop

import (
	"testing"
	"time"
)

// Issue #117: the status names each block by its slug, also a block that was
// removed and whose destructive steps wait: the dialog heads them with a name,
// not an ID.
func TestRemovedBlockKeepsItsNameWhileItsDropWaits(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	d := node("d1", "orders")
	d.Slug = "store"
	r.m.set(d, node("x"))
	r.l.Notify()
	r.settled(1)
	if b := blockOf(t, r.l.Status(), "d1"); b.Name != "store" {
		t.Fatalf("block = %+v", b)
	}

	r.m.set(node("x")) // the block is removed with its table
	r.l.Notify()
	s := r.wait("waiting", state(Waiting))
	if b := blockOf(t, s, "d1"); b.State != Waiting || b.Name != "store" {
		t.Fatalf("removed block = %+v", b)
	}
}
