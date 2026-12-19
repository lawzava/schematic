package logic_test

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/logic"
)

// Review finding: a nested predicate over a big list must end in a budget
// error, recorded on the run, not hang the run.
func TestM42ExpressionBudgetEndsTheRun(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("deep", "step.condition", "api", "deep", `{"expression":"all(input.body.items, all(input.body.items, all(input.body.items, all(input.body.items, # == 0))))"}`),
	}
	r := newRig(t, nodes, []compile.Edge{flow("f1", "deep", "hook", "out")})
	zeros := "[" + strings.Repeat("0,", 999) + "0]"
	start := time.Now()
	w := r.do("api/http.hook", "POST", "/draft/api/go", `{"items":`+zeros+`}`, "Content-Type", "application/json")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "budget") || time.Since(start) > 5*time.Second {
		t.Fatalf("%d %s after %v", w.Code, w.Body, time.Since(start))
	}
	run := r.exec.Runs("api")[0]
	if run.Status != logic.StatusError || !strings.Contains(run.Error, "budget") || run.Steps[0].Status != logic.StatusError {
		t.Fatalf("run = %+v", run)
	}
}

// Review finding: run records and the runs endpoint must not repeat the
// expression source or the literals in it.
func TestM42RunRecordsHideExpressionSource(t *testing.T) {
	secret := "sk-" + "live-SENTINEL"
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("a", "trigger.http", "api", "runtime", `{"method":"GET","path":"/a"}`),
		node("ma", "step.map", "api", "ma", `{"fields":{"n":"int(\"`+secret+`\")"}}`),
		node("b", "trigger.http", "api", "syntax", `{"method":"GET","path":"/b"}`),
		node("mb", "step.map", "api", "mb", `{"fields":{"n":"\"`+secret+`\" +"}}`),
		node("c", "trigger.http", "api", "cond", `{"method":"GET","path":"/c"}`),
		node("mc", "step.condition", "api", "mc", `{"expression":"\"`+secret+`\" * 2"}`),
	}
	edges := []compile.Edge{flow("f1", "ma", "a", "out"), flow("f2", "mb", "b", "out"), flow("f3", "mc", "c", "out")}
	r := newRig(t, nodes, edges)
	for _, key := range []string{"a", "b", "c"} {
		w := r.do("api/http."+key, "GET", "/draft/api/"+key, "")
		if w.Code != 500 || strings.Contains(w.Body.String(), "SENTINEL") {
			t.Errorf("%s: %d %s", key, w.Code, w.Body)
		}
	}
	raw, _ := json.Marshal(r.exec.Runs("api"))
	if len(r.exec.Runs("api")) != 3 || strings.Contains(string(raw), "SENTINEL") || strings.Contains(string(raw), "sk-") {
		t.Fatalf("run records repeat the expression: %s", raw)
	}
}

// Lead request: a run that times out leaves no goroutine behind.
func TestM42TimeoutLeavesNoGoroutines(t *testing.T) {
	// Like the Data API, the handler gives up with 503 when its request ends.
	hang := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		w.WriteHeader(503)
	})
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{"timeoutSeconds":1}`),
		node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
		node("call", "step.call", "api", "call", `{"target":"shop","action":"list","table":"orders"}`),
	}
	edges := []compile.Edge{edge("api-data", "api", "data-api", "data", "data-api", ""), flow("f1", "call", "hook", "out")}
	r := newRig(t, nodes, edges, rigOptions{data: hang})
	r.do("api/http.hook", "GET", "/draft/api/go", "") // warm up
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		if w := r.do("api/http.hook", "GET", "/draft/api/go", ""); w.Code != 504 {
			t.Fatalf("run %d = %d", i, w.Code)
		}
	}
	settleGoroutines(before + 3)
	if after := runtime.NumGoroutine(); after > before+3 {
		t.Fatalf("goroutines %d before, %d after 20 timed-out runs", before, after)
	}
}

func settleGoroutines(limit int) {
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > limit && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// Review finding: a burst of events must not park an unbounded number of
// goroutines. Past the run slots and the queue, events are dropped and the
// drops are recorded as rejected runs.
func TestM42EventBurstIsBounded(t *testing.T) {
	var mu sync.Mutex
	release := make(chan struct{})
	started := 0
	blocking := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		started++
		mu.Unlock()
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"rows":[]}`))
	})
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("evt", "trigger.event", "api", "created", `{"event":"orders.created","source":"data"}`),
		node("call", "step.call", "api", "call", `{"target":"shop","action":"list","table":"orders"}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", ""),
		edge("api-events", "api", "events", "data", "events", ""),
		flow("f1", "call", "evt", "out"),
	}
	r := newRig(t, nodes, edges, rigOptions{data: blocking, cfg: func(c *logic.Config) {
		c.MaxEventRuns, c.MaxEventQueue, c.RunsPerBlock = 2, 3, 500
	}})
	before := runtime.NumGoroutine()
	for i := 0; i < 200; i++ {
		r.exec.Publish(logic.Event{Source: "data", Name: "orders.created", Payload: map[string]any{"i": float64(i)}})
	}
	if grew := runtime.NumGoroutine() - before; grew > 12 {
		t.Fatalf("a burst of 200 events parked %d goroutines", grew)
	}
	rejected := 0
	for _, run := range r.exec.Runs("api") {
		if run.Status == logic.StatusRejected {
			rejected++
		}
	}
	if rejected != 195 {
		t.Fatalf("rejected = %d, want 195 (2 running + 3 queued of 200)", rejected)
	}
	close(release)
	r.exec.Wait()
	ok := 0
	for _, run := range r.exec.Runs("api") {
		if run.Status == logic.StatusOK {
			ok++
		}
	}
	if ok != 5 {
		t.Fatalf("completed runs = %d, want 5", ok)
	}
}
