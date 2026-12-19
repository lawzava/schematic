package form

import "testing"

func TestOwnWriteAdoptsOnlyAtItsRevision(t *testing.T) {
	cases := []struct {
		name          string
		snapVal       string
		snapRev       int64
		w             OwnWrite
		adopt, expire bool
	}{
		{"snapshot before the ack keeps waiting", "A", 4, OwnWrite{Value: "B", Rev: 5}, false, false},
		{"snapshot at the ack showing it adopts", "B", 5, OwnWrite{Value: "B", Rev: 5}, true, true},
		{"snapshot past the ack showing it adopts", "B", 6, OwnWrite{Value: "B", Rev: 5}, true, true},
		{"remote overwrote after the ack expires without adopting", "C", 6, OwnWrite{Value: "B", Rev: 5}, false, true},
		// Review repro: own B acked at 5, remote C at 6 (entry expired then),
		// later a remote B must not be adopted. The entry is gone, so the
		// caller never asks; a snapshot past the ack with a different value
		// is what expires it.
	}
	for _, c := range cases {
		adopt, expire := c.w.Check(c.snapVal, c.snapRev)
		if adopt != c.adopt || expire != c.expire {
			t.Errorf("%s: got adopt=%v expire=%v, want %v %v", c.name, adopt, expire, c.adopt, c.expire)
		}
	}
}

func TestOwnWriteAtAckAccountsForSnapshotsSeenBeforeIt(t *testing.T) {
	cases := []struct {
		name            string
		curRev          int64
		curVal          string
		store, adoptNow bool
	}{
		{"ack before its snapshot: wait for it", 4, "A", true, false},
		{"ack after its own snapshot: adopt now", 5, "B", false, true},
		{"ack at its revision but value differs: neither", 5, "C", false, false},
		{"ack after superseding snapshots: never adopt", 7, "B", false, false},
	}
	for _, c := range cases {
		store, adopt := (OwnWrite{Value: "B", Rev: 5}).AtAck(c.curRev, c.curVal)
		if store != c.store || adopt != c.adoptNow {
			t.Errorf("%s: got store=%v adopt=%v, want %v %v", c.name, store, adopt, c.store, c.adoptNow)
		}
	}
}
