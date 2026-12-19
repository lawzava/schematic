package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// setFault makes the event log fail every write while on (a stand-in for a
// busy or full events.db).
func (e *env) setFault(on bool) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	if on {
		e.live.recordFault = func() error { return errors.New("events.db is busy") }
	} else {
		e.live.recordFault = nil
	}
}

// Prune and replay must be atomic: a replay that does not resync has every
// event after the client's id, with no hole left by a concurrent prune.
func TestBacklogIsAtomicWithPrune(t *testing.T) {
	e := newEnv(t, WithRetention(5))
	node := e.addNode("web")
	e.live.backlogHook = func() { time.Sleep(25 * time.Millisecond) } // let a write land mid-replay
	var wg sync.WaitGroup
	wg.Add(1)
	stop := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(stop)
		for i := range 60 {
			if _, err := e.live.Apply(context.Background(), e.change(tabUser, 1, layoutOp(node, float64(i)))); err != nil {
				t.Errorf("Apply: %v", err)
				return
			}
			time.Sleep(3 * time.Millisecond) // leave the reader room between writes
		}
	}()
	checked := 0
	for {
		select {
		case <-stop:
			wg.Wait()
			if checked == 0 {
				t.Fatal("no replay was checked")
			}
			return
		default:
		}
		upTo := e.live.Seq()
		after := upTo - 5
		evs, resync, err := e.live.backlog(context.Background(), e.project, after, upTo)
		if err != nil {
			t.Fatal(err)
		}
		if resync {
			continue
		}
		checked++
		if int64(len(evs)) != upTo-after {
			t.Fatalf("replay after %d up to %d returned %d events without a resync", after, upTo, len(evs))
		}
		for i, ev := range evs {
			if ev.Seq != after+1+int64(i) {
				t.Fatalf("replay hole: event %d at position %d (after %d)", ev.Seq, i, after)
			}
		}
	}
}

func TestHTTPAcceptsOnlyUserActorWithSession(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("web")
	for _, a := range []model.Actor{
		{Type: model.ActorLLM, ID: "in-app", Session: "s"},
		{Type: model.ActorSystem, ID: "x", Session: "s"},
		{Type: model.ActorAgent, ID: "claude", Session: "s"},
	} {
		code, r, raw := e.post(e.change(a, 1, layoutOp(node, 1)))
		if code != http.StatusForbidden || r.Code != "forbidden_actor" {
			t.Errorf("actor %s: status=%d body=%s", a.Type, code, raw)
		}
	}
	if code, _, raw := e.post(e.change(model.Actor{Type: model.ActorUser}, 1, layoutOp(node, 1))); code != http.StatusBadRequest {
		t.Errorf("user without session: status=%d body=%s", code, raw)
	}
	// The id is optional for now.
	if code, _, raw := e.post(e.change(model.Actor{Type: model.ActorUser, Session: "tab-9"}, 1, layoutOp(node, 1))); code != http.StatusOK {
		t.Errorf("user without id: status=%d body=%s", code, raw)
	}
	if got := e.live.Seq(); got != 2 { // node.add and the one accepted layout change
		t.Errorf("rejected changes produced events: seq = %d, want 2", got)
	}
}

// When the model commits but the event log fails, the change is reported as
// pending, the log heals in the background, and a retry with the same
// idempotency key returns the sequence.
func TestRecordFailureSelfHeals(t *testing.T) {
	e := newEnv(t, WithHealBackoff(10*time.Millisecond))
	node := e.addNode("web") // seq 1
	c := e.subscribe("")
	e.setFault(true)
	ch := e.change(tabUser, 1, layoutOp(node, 5))
	code, r, raw := e.post(ch)
	if code != http.StatusOK || !r.Pending || r.Seq != 0 || r.ChangeID == "" {
		t.Fatalf("POST during fault = %d %s", code, raw)
	}
	// Snapshot must not claim state whose event is not recorded.
	if code := e.get("/snapshot", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("snapshot during fault: status %d, want 503", code)
	}
	e.setFault(false)
	f := c.next(2 * time.Second) // healed by the retry loop
	if f.ID != "2" || f.Event != "change" {
		t.Fatalf("healed event = %+v", f)
	}
	code, again, raw := e.post(ch)
	if code != http.StatusOK || !again.Replayed || again.Pending || again.Seq != 2 || again.ChangeID != r.ChangeID {
		t.Fatalf("retry = %d %s", code, raw)
	}
	var snap struct{ Seq int64 }
	if e.get("/snapshot", &snap) != 200 || snap.Seq != 2 {
		t.Fatalf("snapshot seq = %d", snap.Seq)
	}
	c.expectQuiet(100 * time.Millisecond)
}

// The idempotent-replay path performs the same catch-up, even when the
// background retry has not fired yet.
func TestReplayCatchesUpUnrecordedChange(t *testing.T) {
	e := newEnv(t, WithHealBackoff(time.Hour))
	node := e.addNode("web") // seq 1
	c := e.subscribe("")
	e.setFault(true)
	ch := e.change(tabUser, 1, layoutOp(node, 5))
	if _, r, raw := e.post(ch); !r.Pending {
		t.Fatalf("expected pending: %s", raw)
	}
	e.setFault(false)
	code, again, raw := e.post(ch)
	if code != http.StatusOK || !again.Replayed || again.Pending || again.Seq != 2 {
		t.Fatalf("replay = %d %s", code, raw)
	}
	if f := c.next(time.Second); f.ID != "2" {
		t.Fatalf("event = %+v", f)
	}
}

// A snapshot taken while an event is unrecorded repairs the log first, so its
// seq always covers the state it returns.
func TestSnapshotCatchesUpBeforeReading(t *testing.T) {
	e := newEnv(t, WithHealBackoff(time.Hour))
	node := e.addNode("web") // seq 1
	e.setFault(true)
	if _, r, raw := e.post(e.change(tabUser, 1, layoutOp(node, 5))); !r.Pending {
		t.Fatalf("expected pending: %s", raw)
	}
	e.setFault(false)
	var snap struct {
		Seq    int64
		Layout []json.RawMessage
	}
	if code := e.get("/snapshot", &snap); code != 200 || snap.Seq != 2 || len(snap.Layout) != 1 {
		t.Fatalf("snapshot = %d %+v", code, snap)
	}
}
