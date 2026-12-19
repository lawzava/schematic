package cron_test

import (
	"context"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
)

// Review finding: Apply registered jobs at once, so a failed Caddy load left a
// new cadence running (or a removed schedule stopped) while the old model
// served. Apply now stages; Activate, called by a successful publish, switches.
func TestM42StagedScheduleWaitsForActivate(t *testing.T) {
	r := newRig(t, t0) // 00:00 UTC
	daily := sched("report/schedule.n1", "0 3 * * *", "UTC")
	r.reconcile(daily)

	// Edit the daily trigger to every minute. Apply stages it; the publish
	// that would activate it fails, so Activate is never called.
	minutely := sched("report/schedule.n1", "* * * * *", "UTC")
	p, err := r.a.Plan(context.Background(), "draft", []compile.Resource{minutely})
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Action != "reschedule" {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	if err := r.a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.a.Observe(context.Background(), "draft"); len(got) != 1 || string(got[0].Spec) != string(daily.Spec) {
		t.Fatalf("a staged schedule is observed as active: %+v", got)
	}

	// Ten minutes pass: the new cadence must not fire.
	r.tick(10 * time.Minute)
	r.expectQuiet()
	// The old one still fires at 03:00.
	r.tick(3*time.Hour - 10*time.Minute)
	r.expectFire(fired{"report", "t-report/schedule.n1"})
	r.expectQuiet()

	// A later pass plans again from the active set, so a failed publish
	// leaves nothing behind, and a successful one switches.
	p, err = r.a.Plan(context.Background(), "draft", []compile.Resource{minutely})
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("replan = %+v, %v", p, err)
	}
	if err := r.a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Activate(r.a.Staged(), 0); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if i == 20 {
			t.Fatal("the new cadence never fired")
		}
		r.tick(time.Minute)
		select {
		case <-r.fires:
		case <-time.After(50 * time.Millisecond):
			continue
		}
		break
	}
	if got, _ := r.a.Observe(context.Background(), "draft"); len(got) != 1 || string(got[0].Spec) != string(minutely.Spec) {
		t.Fatalf("after Activate: %+v", got)
	}
}

// A staged removal does not stop the schedule until Activate; and a replan
// that no longer wants the change drops what was staged.
func TestM42StagedChangeIsDroppedByReplan(t *testing.T) {
	r := newRig(t, t0)
	a := sched("report/schedule.a", "0 3 * * *", "UTC")
	r.reconcile(a)

	p, _ := r.a.Plan(context.Background(), "draft", nil)
	if err := r.a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	// The user undoes the removal; the next pass plans the unchanged set.
	if p, _ = r.a.Plan(context.Background(), "draft", []compile.Resource{a}); len(p.Steps) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	if err := r.a.Activate(r.a.Staged(), 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.a.Observe(context.Background(), "draft"); len(got) != 1 {
		t.Fatalf("a dropped removal was activated: %+v", got)
	}
	r.tick(3 * time.Hour)
	r.expectFire(fired{"report", "t-report/schedule.a"})
}
