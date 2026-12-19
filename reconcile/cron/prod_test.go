package cron_test

import (
	"context"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile/cron"
)

// M5.1: an adapter built for prod plans and fires in prod only, and the draft
// adapter still refuses prod.
func TestM51ProdScheduleAdapter(t *testing.T) {
	clock := clockwork.NewFakeClockAt(t0)
	fires := make(chan fired, 4)
	a, err := cron.New(cron.Options{Env: "prod", Clock: clock, Fire: func(_ context.Context, logic, trigger string, _ uint64) { fires <- fired{logic, trigger} }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	if _, err := a.Plan(ctx, "draft", nil); err == nil {
		t.Fatal("the prod adapter planned draft")
	}
	res := sched("report/schedule.n1", "* * * * *", "UTC")
	p, err := a.Plan(ctx, "prod", []compile.Resource{res})
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Action != "register" || p.Env != "prod" {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	if err := a.Apply(ctx, "prod", p, false); err != nil {
		t.Fatal(err)
	}
	if err := a.Activate(a.Staged(), 7); err != nil {
		t.Fatal(err)
	}
	bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := clock.BlockUntilContext(bctx, 1); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	select {
	case got := <-fires:
		if got.logic != "report" {
			t.Fatalf("fired %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the prod schedule never fired")
	}
	if got, err := a.Observe(ctx, "prod"); err != nil || len(got) != 1 {
		t.Fatalf("observe = %+v, %v", got, err)
	}
	if _, err := cron.New(cron.Options{Env: "qa", Fire: func(context.Context, string, string, uint64) {}}); err == nil {
		t.Fatal("an unknown environment was accepted")
	}
}
