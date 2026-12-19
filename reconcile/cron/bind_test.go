package cron_test

import (
	"context"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
)

func (r *rig) stage(desired ...compile.Resource) string {
	r.t.Helper()
	p, err := r.a.Plan(context.Background(), "draft", desired)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(p.Steps) == 0 {
		return ""
	}
	if err := r.a.Apply(context.Background(), "draft", p, false); err != nil {
		r.t.Fatal(err)
	}
	return r.a.Staged()
}

// Review finding: a staging belongs to the plan that made it and to the publish
// that activates it. Activate names the staging it expects; a staging that was
// replaced fails the activation instead of switching in someone else's plan.
func TestM42ActivateIsBoundToItsPlan(t *testing.T) {
	r := newRig(t, t0)
	a := sched("report/schedule.a", "0 3 * * *", "UTC")
	b := sched("report/schedule.b", "0 4 * * *", "UTC")

	if r.a.Staged() != "" {
		t.Fatal("something is staged at the start")
	}
	idA := r.stage(a)
	if idA == "" {
		t.Fatal("Apply staged nothing")
	}
	// Planning something else does not discard what is staged...
	if _, err := r.a.Plan(context.Background(), "draft", []compile.Resource{a, b}); err != nil {
		t.Fatal(err)
	}
	if got := r.a.Staged(); got != idA {
		t.Fatalf("Plan changed the staging: %q, was %q", got, idA)
	}
	// ...until an Apply replaces it, which is explicit.
	idB := r.stage(b)
	if idB == "" || idB == idA {
		t.Fatalf("the replacement has id %q (old %q)", idB, idA)
	}
	if err := r.a.Activate(idA, 1); err == nil {
		t.Fatal("a replaced staging was activated by the old id")
	}
	if got, _ := r.a.Observe(context.Background(), "draft"); len(got) != 0 {
		t.Fatalf("a failed Activate changed the schedules: %+v", got)
	}
	if err := r.a.Activate("", 1); err == nil {
		t.Fatal("Activate with no id switched in a staging")
	}
	if err := r.a.Activate(idB, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.a.Observe(context.Background(), "draft"); len(got) != 1 || got[0].Key != b.Key {
		t.Fatalf("after Activate: %+v", got)
	}
	// Used up: the same id cannot activate twice, and an empty staging is fine.
	if err := r.a.Activate(idB, 2); err == nil {
		t.Fatal("a used staging activated twice")
	}
	if err := r.a.Activate("", 2); err != nil {
		t.Fatalf("nothing staged, no id: %v", err)
	}
}

// A plan that wants what is already active has nothing to stage, and it drops a
// staging left by a failed publish: that is the explicit supersede.
func TestM42EmptyPlanSupersedesTheStaging(t *testing.T) {
	r := newRig(t, t0)
	a := sched("report/schedule.a", "0 3 * * *", "UTC")
	r.reconcile(a)
	id := r.stage() // stage the removal of a
	if id == "" {
		t.Fatal("no staging")
	}
	if _, err := r.a.Plan(context.Background(), "draft", []compile.Resource{a}); err != nil {
		t.Fatal(err)
	}
	if got := r.a.Staged(); got != "" {
		t.Fatalf("an empty plan left %q staged", got)
	}
	if err := r.a.Activate(id, 1); err == nil {
		t.Fatal("the superseded staging activated")
	}
}

// Every job fires with the generation the last Activate gave, so the executor
// can tell a fire from before the publish from one after it.
func TestM42JobsFireWithTheActivatedGeneration(t *testing.T) {
	r := newRig(t, t0)
	a := sched("report/schedule.a", "* * * * *", "UTC")
	id := r.stage(a)
	if err := r.a.Activate(id, 7); err != nil {
		t.Fatal(err)
	}
	next := func() uint64 {
		for i := 0; i < 20; i++ {
			r.tick(time.Minute)
			select {
			case g := <-r.gens:
				return g
			case <-time.After(50 * time.Millisecond):
			}
		}
		t.Fatal("no fire")
		return 0
	}
	if g := next(); g != 7 {
		t.Fatalf("generation = %d, want 7", g)
	}
	// A publish with no schedule change still moves the generation.
	if err := r.a.Activate("", 8); err != nil {
		t.Fatal(err)
	}
	for len(r.gens) > 0 {
		<-r.gens
	}
	if g := next(); g != 8 {
		t.Fatalf("generation = %d, want 8", g)
	}
}
