package logic_test

import (
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
)

// doublings is how deep the shared-reference attack nests. Each level holds two
// references to the one below, so the JSON tree has 2^doublings leaves.
const doublings = 30

// blowup is an expression that is cheap to evaluate and enormous to serialize.
var blowup = "reduce(1.." + itoa(doublings) + ", [#acc, #acc], 'x')"

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

// heapGrowth runs f and returns the highest the heap got above its start.
func heapGrowth(f func()) uint64 {
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var mu sync.Mutex
	peak := base.HeapAlloc
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			mu.Lock()
			peak = max(peak, m.HeapAlloc)
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-done
	mu.Lock()
	defer mu.Unlock()
	return peak - base.HeapAlloc
}

func respondWith(cfg string) ([]compile.Node, []compile.Edge) {
	return []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
		node("reply", "step.respond", "api", "reply", cfg),
	}, []compile.Edge{
		flow("f1", "reply", "hook", "out"),
	}
}

// Review finding: a value with shared references is small in memory and huge as
// JSON. Every place that serializes a run value has a byte cap, so it fails
// fast instead of building the tree after the deadline.
func TestM42RespondBodyIsBounded(t *testing.T) {
	nodes, edges := respondWith(`{"body":{"x":"=` + blowup + `"}}`)
	r := newRig(t, nodes, edges)
	var w interface{ Result() *http.Response }
	_ = w
	start := time.Now()
	var code int
	var body string
	grew := heapGrowth(func() {
		rec := r.do("api/http.hook", "GET", "/draft/api/go", "")
		code, body = rec.Code, rec.Body.String()
	})
	if code != 500 || !strings.Contains(body, "too large") {
		t.Fatalf("%d %.200s", code, body)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if grew > 96<<20 {
		t.Fatalf("the heap grew by %d MiB", grew>>20)
	}
	run := r.exec.Runs("api")[0]
	if run.Status != "error" || !strings.Contains(run.Error, "too large") {
		t.Fatalf("run = %+v", run)
	}
}

func TestM42HeaderAndRequestBodiesAreBounded(t *testing.T) {
	// A header built from the blowup.
	nodes, edges := respondWith(`{"headers":{"X-Big":"=` + blowup + `"}}`)
	r := newRig(t, nodes, edges)
	rec := r.do("api/http.hook", "GET", "/draft/api/go", "")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("header: %d %.200s", rec.Code, rec.Body)
	}

	// A step.call request body and a where filter built from it never reach
	// the Data API.
	var calls atomic.Int32
	counting := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) })
	for name, input := range map[string]string{
		"values": `{"values":{"item":"=` + blowup + `"}}`,
		"where":  `{"where":["=` + blowup + `"]}`,
		"id":     `{"id":"=` + blowup + `"}`,
	} {
		action := map[string]string{"values": "create", "where": "list", "id": "get"}[name]
		nodes = []compile.Node{
			node("api", "logic", "", "api", `{}`),
			node("hook", "trigger.http", "api", "go", `{"method":"GET","path":"/go"}`),
			node("call", "step.call", "api", "call", `{"target":"shop","action":"`+action+`","table":"orders","input":`+input+`}`),
		}
		edges = []compile.Edge{edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"readwrite"}`), flow("f1", "call", "hook", "out")}
		r = newRig(t, nodes, edges, rigOptions{data: counting})
		rec = r.do("api/http.hook", "GET", "/draft/api/go", "")
		if rec.Code != 500 || !strings.Contains(rec.Body.String(), "too large") {
			t.Errorf("%s: %d %.200s", name, rec.Code, rec.Body)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("%d oversized requests reached the Data API", calls.Load())
	}

	// A value handed to another logic block.
	nodes = []compile.Node{
		node("front", "logic", "", "front", `{}`),
		node("hook", "trigger.http", "front", "go", `{"method":"GET","path":"/go"}`),
		node("call", "step.call", "front", "call", `{"target":"helper","action":"entry","input":{"v":"=`+blowup+`"}}`),
		node("helper", "logic", "", "helper", `{}`),
		node("entry", "trigger.http", "helper", "entry", `{"method":"POST","path":"/e"}`),
		node("echo", "step.map", "helper", "echo", `{"fields":{"n":"1"}}`),
	}
	edges = []compile.Edge{edge("fh", "front", "call", "helper", "invoke", ""), flow("f1", "call", "hook", "out"), flow("f2", "echo", "entry", "out")}
	r = newRig(t, nodes, edges)
	rec = r.do("front/http.hook", "GET", "/draft/front/go", "")
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("invoke: %d %.200s", rec.Code, rec.Body)
	}
	if len(r.exec.Runs("helper")) != 0 {
		t.Fatal("the called block ran with an oversized input")
	}
}

func TestM42NormalResponsesStillWork(t *testing.T) {
	nodes, edges := respondWith(`{"headers":{"X-N":"=[1,2]"},"body":{"list":"=map(1..500, # * 2)","text":"=\"é<>&\"","nested":{"a":[{"b":null,"c":true,"d":1.5}]}}}`)
	r := newRig(t, nodes, edges)
	rec := r.do("api/http.hook", "GET", "/draft/api/go", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decode(t, rec)
	list, _ := got["list"].([]any)
	if len(list) != 500 || list[499] != 1000.0 || got["text"] != "é<>&" {
		t.Fatalf("body = %.200s", rec.Body)
	}
	if rec.Header().Get("X-N") != "[1,2]" {
		t.Fatalf("header = %q", rec.Header().Get("X-N"))
	}
}
