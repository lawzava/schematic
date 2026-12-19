package logic_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile/cron"
	"github.com/lawzava/schematic/runtime/logic"
)

// Review finding: between logic.Swap and cron.Activate an old job could fire
// and run the new model at the old cadence. Each published model has a
// generation, each job fires with the generation of its last activation, and a
// fire from another generation is skipped and recorded as skipped.
func TestM42StaleScheduleFireIsSkipped(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("tick", "trigger.schedule", "api", "tick", `{"cron":"0 3 * * *"}`),
		node("echo", "step.map", "api", "echo", `{"fields":{"n":"1"}}`),
	}
	r := newRig(t, nodes, []compile.Edge{flow("f1", "echo", "tick", "out")})
	clock := clockwork.NewFakeClockAt(time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC))
	fired := make(chan struct{}, 8)
	a, err := cron.New(cron.Options{Clock: clock, Fire: func(ctx context.Context, block, trigger string, gen uint64) {
		r.exec.Fire(ctx, block, trigger, gen)
		fired <- struct{}{}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })

	// Publish 1: the model is already in the executor (generation 1); the
	// schedule is staged and activated with that generation.
	var desired []compile.Resource
	for _, res := range r.graph.Resources {
		if res.Kind == "schedule" {
			desired = append(desired, res)
		}
	}
	plan, err := a.Plan(context.Background(), "draft", desired)
	if err != nil || len(plan.Steps) != 1 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if err := a.Apply(context.Background(), "draft", plan, false); err != nil {
		t.Fatal(err)
	}
	if err := a.Activate(a.Staged(), r.exec.Generation()); err != nil {
		t.Fatal(err)
	}
	gen1 := r.exec.Generation()
	if gen1 == 0 {
		t.Fatal("the published model has no generation")
	}

	// Publish 2 swaps the model first; its Activate has not happened yet.
	model, err := logic.ParseGraph(r.graph)
	if err != nil {
		t.Fatal(err)
	}
	r.exec.Swap(model)
	if r.exec.Generation() == gen1 {
		t.Fatal("Swap did not give the model a new generation")
	}
	// The old job fires now, before Activate: it must not run the new model.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := clock.BlockUntilContext(ctx, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(3 * time.Hour)
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("the job never fired")
	}
	runs := r.exec.Runs("api")
	if len(runs) != 1 || runs[0].Status != logic.StatusSkipped || len(runs[0].Steps) != 0 {
		t.Fatalf("runs = %+v, want one skipped run with no steps", runs)
	}
	raw, _ := json.Marshal(runs)
	if len(raw) == 0 {
		t.Fatal("unreadable record")
	}

	// Activate catches up: the next fire carries the new generation and runs.
	if err := a.Activate("", r.exec.Generation()); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if i == 20 {
			t.Fatal("no fire after Activate")
		}
		if err := clock.BlockUntilContext(ctx, 1); err != nil {
			t.Fatal(err)
		}
		clock.Advance(24 * time.Hour)
		select {
		case <-fired:
		case <-time.After(100 * time.Millisecond):
			continue
		}
		break
	}
	runs = r.exec.Runs("api")
	if runs[0].Status != logic.StatusOK || len(runs[0].Steps) != 1 {
		t.Fatalf("after Activate: %+v", runs[0])
	}
}
