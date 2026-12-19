package proj

import "testing"

func TestQueueSendsOneAtATimeInDropOrder(t *testing.T) {
	var p Pending
	p.Drop("a", 1, 1, 10, 10)
	p.Drop("b", 2, 2, 10, 10)
	s, ok := p.Next()
	if !ok || s.ID != "a" {
		t.Fatalf("first send = %+v %v, want a", s, ok)
	}
	if _, ok := p.Next(); ok {
		t.Fatal("b must wait until the write of a returned")
	}
	p.Acked("a", s.Token, 5)
	p.Finished()
	s, ok = p.Next()
	if !ok || s.ID != "b" {
		t.Fatalf("second send = %+v %v, want b", s, ok)
	}
}

func TestQueueCoalescesPerBlockToTheLatestPosition(t *testing.T) {
	var p Pending
	p.Drop("a", 1, 1, 10, 10)
	p.Drop("b", 5, 5, 10, 10)
	n := p.Drop("a", 9, 9, 10, 10)
	s, _ := p.Next()
	if s.ID != "a" || s.Geom.X != 9 || s.Token != n {
		t.Fatalf("send = %+v, want a at its latest position", s)
	}
	p.Finished()
	s, _ = p.Next()
	if s.ID != "b" {
		t.Fatalf("send = %+v, want b", s)
	}
	p.Finished()
	if _, ok := p.Next(); ok {
		t.Fatal("a was coalesced into one write; nothing is left")
	}
}

func TestQueueDropDuringFlightIsSentAfterwards(t *testing.T) {
	var p Pending
	n1 := p.Drop("a", 1, 1, 10, 10)
	s, _ := p.Next()
	n2 := p.Drop("a", 2, 2, 10, 10)
	p.Acked("a", s.Token, 3) // late ack of the first write
	if p.Settle(100) {
		t.Fatal("the newer drop is still pending; nothing may be settled")
	}
	if g, ok := p.Get("a"); !ok || g.X != 2 {
		t.Fatalf("pending = %+v %v", g, ok)
	}
	p.Finished()
	s, ok := p.Next()
	if !ok || s.Token != n2 || n2 == n1 || s.Geom.X != 2 {
		t.Fatalf("send = %+v %v", s, ok)
	}
}

func TestSettleAndFailedReportRemovals(t *testing.T) {
	var p Pending
	n := p.Drop("a", 1, 1, 1, 1)
	if p.Settle(10) {
		t.Fatal("an unacknowledged drop is not settled")
	}
	p.Acked("a", n, 4)
	if !p.Settle(4) {
		t.Fatal("settling removed an override; the caller must rebuild")
	}
	if p.Settle(4) {
		t.Fatal("nothing left to settle")
	}
	n = p.Drop("b", 1, 1, 1, 1)
	if !p.Failed("b", n) {
		t.Fatal("a failed drop was removed; the caller must rebuild")
	}
	if p.Failed("b", n) {
		t.Fatal("already removed")
	}
}
