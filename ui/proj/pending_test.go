package proj

import "testing"

func TestPendingLifecycle(t *testing.T) {
	var p Pending
	p.Drop("a", 1, 2, 10, 20)
	if g, ok := p.Get("a"); !ok || g.X != 1 || g.Y != 2 {
		t.Fatalf("get = %+v %v", g, ok)
	}
	// Not acknowledged yet: a snapshot cannot settle it.
	p.Settle(100)
	if _, ok := p.Get("a"); !ok {
		t.Fatal("an unacknowledged drop must survive a snapshot")
	}
	p.Acked("a", 1, 7)
	p.Settle(6)
	if _, ok := p.Get("a"); !ok {
		t.Fatal("snapshot older than the ack must not settle the drop")
	}
	p.Settle(7)
	if _, ok := p.Get("a"); ok {
		t.Fatal("snapshot at the ack seq settles the drop")
	}
}

func TestPendingNewerDropWins(t *testing.T) {
	var p Pending
	n1 := p.Drop("a", 1, 1, 5, 5)
	p.Drop("a", 2, 2, 5, 5)
	p.Acked("a", n1, 3) // ack of the first drop must not settle the second
	p.Settle(10)
	if g, ok := p.Get("a"); !ok || g.X != 2 {
		t.Fatalf("%+v %v", g, ok)
	}
}

func TestPendingFailedAndAckWithoutSeq(t *testing.T) {
	var p Pending
	n := p.Drop("a", 1, 1, 5, 5)
	p.Failed("a", n)
	if _, ok := p.Get("a"); ok {
		t.Fatal("failed drop is forgotten")
	}
	n = p.Drop("b", 1, 1, 5, 5)
	p.Acked("b", n, 0) // seq unknown (event not recorded yet): settle at the next snapshot
	p.Settle(1)
	if _, ok := p.Get("b"); ok {
		t.Fatal("ack without seq settles at the next snapshot")
	}
}

func TestPendingFailedOfOlderDropKeepsNewer(t *testing.T) {
	var p Pending
	n1 := p.Drop("a", 1, 1, 5, 5)
	p.Drop("a", 2, 2, 5, 5)
	p.Failed("a", n1)
	if g, ok := p.Get("a"); !ok || g.X != 2 {
		t.Fatalf("%+v %v", g, ok)
	}
}
