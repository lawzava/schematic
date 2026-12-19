package cron_test

import (
	"context"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Review finding: Apply compared only the number of steps, so a plan whose
// guard belongs to "register B" could carry the steps of "unregister A" and
// run them.
func TestM42ApplyRejectsSwappedSteps(t *testing.T) {
	r := newRig(t, t0)
	a := sched("report/schedule.a", "* * * * *", "UTC")
	b := sched("report/schedule.b", "* * * * *", "UTC")
	r.reconcile(a)

	registerB, err := r.a.Plan(context.Background(), "draft", []compile.Resource{a, b})
	if err != nil || len(registerB.Steps) != 1 || registerB.Steps[0].Action != "register" {
		t.Fatalf("register plan = %+v, %v", registerB, err)
	}
	unregisterA, err := r.a.Plan(context.Background(), "draft", nil)
	if err != nil || len(unregisterA.Steps) != 1 || unregisterA.Steps[0].Action != "unregister" {
		t.Fatalf("unregister plan = %+v, %v", unregisterA, err)
	}

	forged := registerB
	forged.Steps = unregisterA.Steps
	if err := r.a.Apply(context.Background(), "draft", forged, false); err == nil {
		t.Fatal("a plan with another plan's steps was applied")
	}
	got, _ := r.a.Observe(context.Background(), "draft")
	if len(got) != 1 || got[0].Key != a.Key {
		t.Fatalf("a forged plan changed the schedules: %+v", got)
	}

	// Same key and action, different safety or detail, is also not the plan.
	forged = registerB
	forged.Steps = append([]reconcile.Step(nil), registerB.Steps...)
	forged.Steps[0].Detail = "something else"
	if err := r.a.Apply(context.Background(), "draft", forged, false); err == nil {
		t.Fatal("a plan with an edited step was applied")
	}

	// The genuine plan still applies.
	if err := r.a.Apply(context.Background(), "draft", registerB, false); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Activate(r.a.Staged(), 0); err != nil {
		t.Fatal(err)
	}
	if got, _ = r.a.Observe(context.Background(), "draft"); len(got) != 2 {
		t.Fatalf("after the genuine plan: %+v", got)
	}
}
