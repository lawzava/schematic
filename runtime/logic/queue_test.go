package logic_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/logic"
)

// Review finding: an event that waits for a run slot must not get a fresh
// timeout when it finally runs. Its deadline starts at admission, and an event
// whose deadline passed while it waited is recorded as timed out, unrun.
func TestM42QueuedEventKeepsItsDeadline(t *testing.T) {
	var started atomic.Int32
	// Like the Data API, the handler gives up with 503 when its request ends.
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		<-r.Context().Done()
		// Hold the only run slot a little past this run's own deadline, so the
		// queued event's deadline (set at the same admission time) has surely
		// passed before the slot frees; otherwise the two timers race.
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(503)
	})
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":1}`), // 100 ms in this rig
		node("evt", "trigger.event", "api", "created", `{"event":"orders.created","source":"data"}`),
		node("call", "step.call", "api", "call", `{"target":"shop","action":"list","table":"orders"}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", ""),
		edge("api-events", "api", "events", "data", "events", ""),
		flow("f1", "call", "evt", "out"),
	}
	r := newRig(t, nodes, edges, rigOptions{data: slow, cfg: func(c *logic.Config) { c.MaxEventRuns = 1 }})
	r.exec.Publish(logic.Event{Source: "data", Name: "orders.created"})
	r.exec.Publish(logic.Event{Source: "data", Name: "orders.created"})
	r.exec.Wait()

	if n := started.Load(); n != 1 {
		t.Fatalf("%d events reached the Data API, want 1: the queued one had no time left", n)
	}
	runs := r.exec.Runs("api")
	if len(runs) != 2 {
		t.Fatalf("runs = %+v", runs)
	}
	for _, run := range runs {
		if run.Status != logic.StatusTimeout {
			t.Fatalf("run %s = %s (%s), want timeout", run.ID, run.Status, run.Error)
		}
	}
	waited := 0
	for _, run := range runs {
		if len(run.Steps) == 0 {
			waited++
		}
	}
	if waited != 1 {
		t.Fatalf("%d runs timed out before running a step, want 1", waited)
	}
}
