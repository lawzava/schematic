package inkmodel

import "testing"

func TestBridgeQueueDropsOldestMovesKeepsContactEdges(t *testing.T) {
	var q Queue
	q.Push(Sample{Kind: "pointerdown", ID: 1, PointerType: "touch"})
	q.Push(Sample{Kind: "pointerdown", ID: 2, PointerType: "pen"})
	for i := 0; i < 5000; i++ {
		q.Push(Sample{Kind: "pointermove", ID: 2, X: float64(i)})
	}
	q.Push(Sample{Kind: "pointerup", ID: 1})
	q.Push(Sample{Kind: "pointerup", ID: 2})
	events := q.Take()
	if len(events) > 1024 || len(events) < 5 {
		t.Fatalf("bridge queue size = %d", len(events))
	}
	if events[0].Kind != "pointerdown" || events[0].ID != 1 || events[1].Kind != "pointerdown" || events[1].ID != 2 {
		t.Fatal("downs lost or reordered")
	}
	if events[len(events)-2].Kind != "pointerup" || events[len(events)-2].ID != 1 || events[len(events)-1].Kind != "pointerup" || events[len(events)-1].ID != 2 {
		t.Fatal("ups lost or reordered")
	}
	if events[2].X == 0 || events[len(events)-3].X != 4999 {
		t.Fatal("queue must discard oldest moves, retain newest")
	}
	if len(q.Take()) != 0 {
		t.Fatal("take must drain")
	}
}

func TestBridgeQueueReservesEndsAndBoundsLifecycleFlood(t *testing.T) {
	var q Queue
	admitted := 0
	for id := 1; id <= 5000; id++ {
		if q.Push(Sample{Kind: "pointerdown", ID: id}) {
			admitted++
			if !q.Push(Sample{Kind: "pointercancel", ID: id}) {
				t.Fatal("admitted contact lost its terminal event")
			}
		}
	}
	events := q.Take()
	if len(events) > 1024 || admitted == 0 || len(events) != admitted*2 {
		t.Fatalf("lifecycle flood size=%d admitted=%d", len(events), admitted)
	}
	for i := 0; i < len(events); i += 2 {
		if events[i].Kind != "pointerdown" || events[i+1].Kind != "pointercancel" || events[i].ID != events[i+1].ID {
			t.Fatal("admitted lifecycle reordered")
		}
	}
	if !q.Push(Sample{Kind: "pointerdown", ID: 6000}) {
		t.Fatal("drained queue must accept new contacts")
	}
	q.Push(Sample{Kind: "blur"})
	events = q.Take()
	if len(events) != 1 || events[0].Kind != "blur" || q.Push(Sample{Kind: "pointermove", ID: 6000}) {
		t.Fatal("blur must reset queued and active contacts")
	}
}

func TestBridgeQueueRetainsEndsAcrossFrames(t *testing.T) {
	var q Queue
	for id := 0; id < 5000; id++ {
		q.Push(Sample{Kind: "pointerdown", ID: id})
	}
	starts := q.Take()
	if len(starts) == 0 || len(starts) > 32 {
		t.Fatalf("unbounded contacts: %d", len(starts))
	}
	for i := 0; i < 5000; i++ {
		q.Push(Sample{Kind: "pointermove", ID: starts[0].ID})
	}
	for _, s := range starts {
		if !q.Push(Sample{Kind: "lostpointercapture", ID: s.ID}) {
			t.Fatal("full move queue dropped a contact end")
		}
	}
	ends := q.Take()
	if len(ends) > 1024 {
		t.Fatal("queue over limit")
	}
	for i, s := range starts {
		end := ends[len(ends)-len(starts)+i]
		if end.Kind != "lostpointercapture" || end.ID != s.ID {
			t.Fatal("end lost")
		}
	}
}
