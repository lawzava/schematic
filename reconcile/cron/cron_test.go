package cron_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
	"github.com/lawzava/schematic/reconcile/cron"
)

type fired struct{ logic, trigger string }

type rig struct {
	t     *testing.T
	a     *cron.Adapter
	clock *clockwork.FakeClock
	fires chan fired
	gens  chan uint64
}

func newRig(t *testing.T, start time.Time) *rig {
	t.Helper()
	clock := clockwork.NewFakeClockAt(start)
	r := &rig{t: t, clock: clock, fires: make(chan fired, 32), gens: make(chan uint64, 32)}
	a, err := cron.New(cron.Options{Clock: clock, Fire: func(_ context.Context, logic, trigger string, gen uint64) {
		r.gens <- gen
		r.fires <- fired{logic, trigger}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	r.a = a
	return r
}

func sched(key, expr, tz string) compile.Resource {
	owner, _, _ := strings.Cut(key, "/")
	spec, _ := json.Marshal(map[string]any{"cron": expr, "tz": tz, "logic": owner, "trigger": "t-" + key, "slug": "every"})
	return compile.Resource{Key: key, Kind: "schedule", Owner: owner, Spec: spec}
}

// reconcile plans and applies desired, returning the plan.
func (r *rig) reconcile(desired ...compile.Resource) reconcile.Plan {
	r.t.Helper()
	p, err := r.a.Plan(context.Background(), "draft", desired)
	if err != nil {
		r.t.Fatalf("plan: %v", err)
	}
	if err := r.a.Apply(context.Background(), "draft", p, false); err != nil {
		r.t.Fatalf("apply: %v", err)
	}
	if err := r.a.Activate(r.a.Staged(), 0); err != nil {
		r.t.Fatalf("activate: %v", err)
	}
	return p
}

// tick moves the fake clock once the scheduler is waiting on it.
func (r *rig) tick(d time.Duration) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.clock.BlockUntilContext(ctx, 1); err != nil {
		r.t.Fatalf("the scheduler never waited on the clock: %v", err)
	}
	r.clock.Advance(d)
}

func (r *rig) expectFire(want fired) {
	r.t.Helper()
	select {
	case got := <-r.fires:
		if got != want {
			r.t.Fatalf("fired %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		r.t.Fatalf("%+v never fired", want)
	}
}

func (r *rig) expectQuiet() {
	r.t.Helper()
	select {
	case got := <-r.fires:
		r.t.Fatalf("unexpected fire %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
}

var t0 = time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)

// M4.2: a schedule registration fires on the fake clock and stops after the
// schedule is removed.
func TestM42ScheduleFiresAndStopsAfterRemoval(t *testing.T) {
	r := newRig(t, t0)
	p := r.reconcile(sched("report/schedule.n1", "*/5 * * * *", "UTC"))
	if len(p.Steps) != 1 || p.Steps[0].Action != "register" || p.Steps[0].Safety != reconcile.Safe {
		t.Fatalf("plan = %+v", p)
	}
	r.tick(5 * time.Minute)
	r.expectFire(fired{"report", "t-report/schedule.n1"})
	// The scheduler computes its next wake-up after the fire, so advance in
	// steps until it fires again rather than assume when it is waiting.
	for i := 0; ; i++ {
		if i == 20 {
			t.Fatal("the schedule never fired a second time")
		}
		r.tick(5 * time.Minute)
		select {
		case got := <-r.fires:
			if got != (fired{"report", "t-report/schedule.n1"}) {
				t.Fatalf("fired %+v", got)
			}
		case <-time.After(50 * time.Millisecond):
			continue
		}
		break
	}
	// Let fires that the extra advances queued arrive before the removal.
	for drained := false; !drained; {
		select {
		case <-r.fires:
		case <-time.After(100 * time.Millisecond):
			drained = true
		}
	}

	// Removing the schedule is disruptive, never destructive: it needs no
	// confirmation and drops no data.
	p, err := r.a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Action != "unregister" || p.Steps[0].Safety != reconcile.Disruptive || p.Destructive() {
		t.Fatalf("removal plan = %+v", p)
	}
	if err := r.a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if err := r.a.Activate(r.a.Staged(), 0); err != nil {
		t.Fatal(err)
	}
	got, err := r.a.Observe(context.Background(), "draft")
	if err != nil || len(got) != 0 {
		t.Fatalf("observe after removal = %+v, %v", got, err)
	}
	r.clock.Advance(time.Hour)
	r.expectQuiet()
}

func TestM42ScheduleObserveAndIdempotentPlan(t *testing.T) {
	r := newRig(t, t0)
	res := sched("report/schedule.n1", "0 * * * *", "UTC")
	r.reconcile(res)
	got, err := r.a.Observe(context.Background(), "draft")
	if err != nil || len(got) != 1 || got[0].Key != res.Key || got[0].Kind != "schedule" || got[0].Owner != "report" {
		t.Fatalf("observe = %+v, %v", got, err)
	}
	p, err := r.a.Plan(context.Background(), "draft", []compile.Resource{res})
	if err != nil || len(p.Steps) != 0 {
		t.Fatalf("second plan = %+v, %v", p, err)
	}
	if k := r.a.Kinds(); len(k) != 1 || k[0] != "schedule" {
		t.Fatalf("kinds = %v", k)
	}
}

func TestM42ScheduleChangeReschedules(t *testing.T) {
	r := newRig(t, t0)
	r.reconcile(sched("report/schedule.n1", "*/10 * * * *", "UTC"))
	p := r.reconcile(sched("report/schedule.n1", "*/2 * * * *", "UTC"))
	if len(p.Steps) != 1 || p.Steps[0].Action != "reschedule" || p.Steps[0].Safety != reconcile.Disruptive {
		t.Fatalf("plan = %+v", p)
	}
	r.tick(2 * time.Minute)
	r.expectFire(fired{"report", "t-report/schedule.n1"})
	got, _ := r.a.Observe(context.Background(), "draft")
	if len(got) != 1 {
		t.Fatalf("observe = %+v", got)
	}
}

func TestM42ScheduleTimezone(t *testing.T) {
	r := newRig(t, t0)
	// 09:00 in New York is 14:00 UTC in January.
	r.reconcile(sched("report/schedule.n1", "0 9 * * *", "America/New_York"))
	r.tick(13*time.Hour + 59*time.Minute)
	r.expectQuiet()
	r.tick(time.Minute)
	r.expectFire(fired{"report", "t-report/schedule.n1"})
}

func TestM42SchedulePlanRejectsBadInput(t *testing.T) {
	r := newRig(t, t0)
	for name, res := range map[string]compile.Resource{
		"bad cron":    sched("report/schedule.n1", "not a cron", "UTC"),
		"bad zone":    sched("report/schedule.n1", "* * * * *", "Mars/Olympus"),
		"empty cron":  sched("report/schedule.n1", "", "UTC"),
		"wrong kind":  {Key: "report/other", Kind: "route", Owner: "report", Spec: json.RawMessage(`{}`)},
		"broken spec": {Key: "report/schedule.n1", Kind: "schedule", Owner: "report", Spec: json.RawMessage(`[`)},
	} {
		if _, err := r.a.Plan(context.Background(), "draft", []compile.Resource{res}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if got, _ := r.a.Observe(context.Background(), "draft"); len(got) != 0 {
		t.Errorf("a rejected plan registered %+v", got)
	}
}

func TestM42ScheduleDraftOnlyAndStalePlans(t *testing.T) {
	r := newRig(t, t0)
	if _, err := r.a.Plan(context.Background(), "prod", nil); err == nil {
		t.Error("prod was planned")
	}
	if _, err := r.a.Observe(context.Background(), "prod"); err == nil {
		t.Error("prod was observed")
	}
	res := sched("report/schedule.n1", "* * * * *", "UTC")
	stale, err := r.a.Plan(context.Background(), "draft", []compile.Resource{res})
	if err != nil {
		t.Fatal(err)
	}
	r.reconcile(sched("report/schedule.n2", "* * * * *", "UTC"))
	if err := r.a.Apply(context.Background(), "draft", stale, false); err == nil {
		t.Error("a plan made before another apply was accepted")
	}
	if err := r.a.Apply(context.Background(), "draft", reconcile.Plan{Env: "draft", Guard: "made-up"}, false); err == nil {
		t.Error("an unknown guard was accepted")
	}
	if err := r.a.Apply(context.Background(), "prod", stale, false); err == nil {
		t.Error("apply in prod was accepted")
	}
}

func TestM42ScheduleCloseStopsFiring(t *testing.T) {
	r := newRig(t, t0)
	r.reconcile(sched("report/schedule.n1", "* * * * *", "UTC"))
	if err := r.a.Close(); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(10 * time.Minute)
	r.expectQuiet()
}
