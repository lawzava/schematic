package proj

import (
	"encoding/json"
	"testing"
)

func TestPendingInkSeparatesCoalescedDrops(t *testing.T) {
	var p Pending
	first := p.Drop("a", 1, 2, 3, 4)
	p.Enqueue("ink.add", json.RawMessage(`{"id":"i1","strokes":{}}`))
	p.Drop("a", 5, 6, 3, 4)
	latest := p.Drop("a", 9, 10, 3, 4)
	for i, want := range []Send{
		{ID: "a", Geom: Geom{1, 2, 3, 4}, Token: first},
		{Type: "ink.add"},
		{ID: "a", Geom: Geom{9, 10, 3, 4}, Token: latest},
	} {
		got, ok := p.Next()
		if !ok || got.ID != want.ID || got.Type != want.Type || got.Geom != want.Geom || got.Token != want.Token {
			t.Fatalf("write %d = %+v, %v; want %+v", i, got, ok, want)
		}
		if i == 0 {
			p.Acked("a", got.Token, 10)
			if p.Settle(10) || p.Failed("a", got.Token) {
				t.Fatal("older write removed newer override")
			}
		}
		p.Finished()
	}
	if _, ok := p.Next(); ok {
		t.Fatal("adjacent later drops were not coalesced")
	}
}

func TestInkSnapshotAndQueueSharesLayoutOrder(t *testing.T) {
	snap, err := ParseSnapshot([]byte(`{"revision":7,"seq":12,"ink":[{"id":"i1","strokes":{"points":[{"x":1,"y":2,"pressure":0.5}]}}]}`))
	if err != nil || len(snap.Ink) != 1 || snap.Ink[0].ID != "i1" || len(snap.Ink[0].Strokes) == 0 {
		t.Fatalf("snapshot discarded ink: %+v %v", snap, err)
	}
	var p Pending
	p.Drop("a", 1, 2, 3, 4)
	args := json.RawMessage(`{"strokes":{"points":[{"x":1,"y":2,"pressure":0.5}]}}`)
	p.Enqueue("ink.add", args)
	args[0] = 'x' // queue owns its bytes
	p.Enqueue("ink.remove", json.RawMessage(`{"id":"i1"}`))
	p.Drop("b", 4, 3, 2, 1)
	for i, typ := range []string{"layout.set", "ink.add", "ink.remove", "layout.set"} {
		s, ok := p.Next()
		if !ok {
			t.Fatalf("queue stopped at %d", i)
		}
		if _, ok := p.Next(); ok {
			t.Fatal("overlapping writes")
		}
		body, err := s.Change("tab-test", "key", 7)
		if err != nil {
			t.Fatal(err)
		}
		var ch struct {
			BaseRevision int64 `json:"baseRevision"`
			Actor        struct {
				Type    string
				Session string
			} `json:"actor"`
			IdempotencyKey string `json:"idempotencyKey"`
			Ops            []struct {
				Type string
				Args json.RawMessage
			} `json:"ops"`
		}
		if err := json.Unmarshal(body, &ch); err != nil {
			t.Fatal(err)
		}
		if ch.Actor.Type != "user" || ch.Actor.Session != "tab-test" || ch.BaseRevision != 7 || ch.IdempotencyKey != "key" || len(ch.Ops) != 1 || ch.Ops[0].Type != typ {
			t.Fatalf("wire=%s want %s", body, typ)
		}
		// Ink acknowledgements must not clear a pending block layout.
		if s.Type != "" {
			if p.Failed(s.ID, s.Token) {
				t.Fatal("ink cleared a layout override")
			}
		}
		p.Finished()
	}
	if _, ok := p.Next(); ok {
		t.Fatal("unexpected extra write")
	}
	if g, ok := p.Get("a"); !ok || g.X != 1 {
		t.Fatal("layout override was lost")
	}
}
