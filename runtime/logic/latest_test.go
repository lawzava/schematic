package logic_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/runtime/logic"
)

// M4.2 (issue #114): Latest gives the newest outcome of every logic block, so
// the canvas can mark a block whose last run failed without one request per
// block. A skipped schedule fire ran nothing and does not replace the outcome
// before it. OnRun hears every record the executor keeps.
func TestM42LatestRunPerBlockAndOnRun(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("tick", "trigger.schedule", "api", "tick", `{"cron":"* * * * *"}`),
		node("check", "step.condition", "api", "check", `{"expression":"input.ok"}`),
		node("ops", "logic", "", "ops", `{}`),
		node("beat", "trigger.schedule", "ops", "beat", `{"cron":"* * * * *"}`),
		node("echo", "step.map", "ops", "echo", `{"fields":{"t":"trigger.trigger"}}`),
	}
	edges := []compile.Edge{flow("f1", "check", "tick", "out"), flow("f2", "echo", "beat", "out")}
	var mu sync.Mutex
	var heard []string
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) {
		c.OnRun = func(run logic.Run) {
			mu.Lock()
			defer mu.Unlock()
			heard = append(heard, run.Block+":"+run.Status)
		}
	}})
	ctx := context.Background()
	if got := r.exec.Latest(); len(got) != 0 {
		t.Fatalf("Latest before any run = %+v", got)
	}

	if _, err := r.exec.Execute(ctx, "api", "tick", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	r.exec.Fire(ctx, "ops", "beat", r.exec.Generation())
	latest := r.exec.Latest()
	if len(latest) != 2 || latest[0].Block != "api" || latest[0].Status != logic.StatusOK || latest[1].Block != "ops" {
		t.Fatalf("Latest = %+v", latest)
	}

	if _, err := r.exec.Execute(ctx, "api", "tick", map[string]any{"ok": "yes"}); err == nil {
		t.Fatal("a condition on a string did not fail")
	}
	latest = r.exec.Latest()
	if latest[0].Status != logic.StatusError || !strings.HasPrefix(latest[0].Error, "step check: ") {
		t.Fatalf("after a failure Latest = %+v", latest[0])
	}

	// A fire from an old model is recorded as skipped and keeps the failure.
	r.exec.Fire(ctx, "api", "tick", r.exec.Generation()+7)
	if runs := r.exec.Runs("api"); runs[0].Status != logic.StatusSkipped {
		t.Fatalf("newest run = %+v, want skipped", runs[0])
	}
	if got := r.exec.Latest()[0]; got.Status != logic.StatusError {
		t.Fatalf("a skipped fire replaced the outcome: %+v", got)
	}

	if _, err := r.exec.Execute(ctx, "api", "tick", map[string]any{"ok": false}); err != nil {
		t.Fatal(err)
	}
	if got := r.exec.Latest()[0]; got.Status != logic.StatusOK {
		t.Fatalf("a later success did not replace the failure: %+v", got)
	}

	mu.Lock()
	defer mu.Unlock()
	want := "api:ok ops:ok api:error api:skipped api:ok"
	if got := strings.Join(heard, " "); got != want {
		t.Fatalf("OnRun heard %q, want %q", got, want)
	}
}

// Review F1 (issue #114): the latest outcome outlives the history ring. A
// failure followed by more skipped fires than the ring holds still reports
// failed. A block that a new model no longer has loses its records and its
// outcome, so the log does not grow with every block ever seen.
func TestM42LatestOutlivesTheRingAndRemovedBlocksAreDropped(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("tick", "trigger.schedule", "api", "tick", `{"cron":"* * * * *"}`),
		node("check", "step.condition", "api", "check", `{"expression":"input.ok"}`),
		node("ops", "logic", "", "ops", `{}`),
		node("beat", "trigger.schedule", "ops", "beat", `{"cron":"* * * * *"}`),
		node("echo", "step.map", "ops", "echo", `{"fields":{"t":"trigger.trigger"}}`),
	}
	edges := []compile.Edge{flow("f1", "check", "tick", "out"), flow("f2", "echo", "beat", "out")}
	r := newRig(t, nodes, edges, rigOptions{cfg: func(c *logic.Config) { c.RunsPerBlock = 3 }})
	ctx := context.Background()
	if _, err := r.exec.Execute(ctx, "api", "tick", map[string]any{"ok": "yes"}); err == nil {
		t.Fatal("a condition on a string did not fail")
	}
	r.exec.Fire(ctx, "ops", "beat", r.exec.Generation())
	for range 5 {
		r.exec.Fire(ctx, "api", "tick", r.exec.Generation()+7) // skipped
	}
	runs := r.exec.Runs("api")
	if len(runs) != 3 || runs[0].Status != logic.StatusSkipped || runs[2].Status != logic.StatusSkipped {
		t.Fatalf("ring = %+v, want three skipped fires", runs)
	}
	latest := r.exec.Latest()
	if len(latest) != 2 || latest[0].Block != "api" || latest[0].Status != logic.StatusError {
		t.Fatalf("Latest after the ring wrapped = %+v, want the failure", latest)
	}

	// A new model without "ops": its records and outcome go; "api" keeps both.
	graph, problems := compile.Compile(compile.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: append(
		[]compile.Node{node("data", "data", "", "shop", `{"tables":[`+ordersTable+`]}`)}, nodes[:3]...), Edges: edges[:1]},
		compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	if len(problems) != 0 {
		t.Fatalf("compile: %+v", problems)
	}
	m, err := logic.ParseGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	r.exec.Swap(m)
	if got := r.exec.Runs("ops"); len(got) != 0 {
		t.Fatalf("a removed block kept its runs: %+v", got)
	}
	latest = r.exec.Latest()
	if len(latest) != 1 || latest[0].Block != "api" || latest[0].Status != logic.StatusError || len(r.exec.Runs("api")) != 3 {
		t.Fatalf("after the swap Latest = %+v", latest)
	}
	// A late record of the removed block (a fire of the old schedule) goes
	// with the next publish at the latest.
	r.exec.Fire(ctx, "ops", "beat", r.exec.Generation()-1)
	r.exec.Swap(m)
	if got := r.exec.Runs("ops"); len(got) != 0 {
		t.Fatalf("a removed block kept a record after the next publish: %+v", got)
	}
}

// Review F2 (issue #114): runs are ordered by when they finished, and the
// latest outcome is the run that finished last. When an older slow run fails
// after a newer fast run succeeded, both the list and Latest put the failure
// first.
func TestM42OverlappingRunsOrderByFinish(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	data := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("slow", "trigger.schedule", "api", "slow", `{"cron":"* * * * *"}`),
		node("load", "step.call", "api", "load", `{"target":"shop","action":"list","table":"orders"}`),
		node("fast", "trigger.schedule", "api", "fast", `{"cron":"* * * * *"}`),
		node("echo", "step.map", "api", "echo", `{"fields":{"t":"1"}}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"read"}`),
		flow("f1", "load", "slow", "out"), flow("f2", "echo", "fast", "out"),
	}
	r := newRig(t, nodes, edges, rigOptions{data: data})
	ctx := context.Background()
	done := make(chan error, 1)
	go func() { _, err := r.exec.Execute(ctx, "api", "slow", map[string]any{}); done <- err }()
	<-entered
	time.Sleep(5 * time.Millisecond) // the fast run starts strictly later
	if _, err := r.exec.Execute(ctx, "api", "fast", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("the slow run did not fail")
	}
	runs := r.exec.Runs("api")
	if len(runs) != 2 || runs[0].Status != logic.StatusError || runs[1].Status != logic.StatusOK || !runs[0].StartedAt.Before(runs[1].StartedAt) {
		t.Fatalf("runs = %+v, want the slow failure (started first, finished last) first", runs)
	}
	if latest := r.exec.Latest(); len(latest) != 1 || latest[0].ID != runs[0].ID {
		t.Fatalf("Latest = %+v, want %s, the first run listed", latest, runs[0].ID)
	}
}
