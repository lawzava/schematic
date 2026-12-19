package loop

import (
	"context"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// siteAdapter removes a site the way reconcile/static does: a disruptive
// step, not a destructive one.
type siteAdapter struct{ *fakeAdapter }

func (s siteAdapter) Plan(ctx context.Context, env string, desired []compile.Resource) (reconcile.Plan, error) {
	p, err := s.fakeAdapter.Plan(ctx, env, desired)
	for i, st := range p.Steps {
		if st.Action == "drop" {
			p.Steps[i] = reconcile.Step{Key: st.Key, Action: "remove", Safety: reconcile.Disruptive}
		}
	}
	return p, err
}

// Review of #117 (F1): confirming a paused pass applies all of it, so the
// waiting status lists every step it holds with its safety, not only the
// destructive ones: here a table drop and a frontend's site removal.
func TestWaitingStatusListsEveryPausedStep(t *testing.T) {
	site := siteAdapter{newFakeKind("fake.alt")}
	r := newRig(t, 10*time.Millisecond, func(c *Config) { c.Adapters = []reconcile.Adapter{c.Adapters[0], site} })
	r.m.set(node("d", "orders"), node("web", "alt.site"), node("x"))
	r.l.Notify()
	r.settled(1)

	r.m.set(node("x"))
	r.l.Notify()
	s := r.wait("waiting", state(Waiting))
	d, web := blockOf(t, s, "d"), blockOf(t, s, "web")
	if d.State != Waiting || len(d.Steps) != 1 || d.Steps[0].Action != "drop" || d.Steps[0].Safety != "destructive" {
		t.Fatalf("data block = %+v", d)
	}
	if web.State != Pending || len(web.Steps) != 1 || web.Steps[0].Action != "remove" || web.Steps[0].Safety != "disruptive" ||
		web.Steps[0].Description != "Remove the site files; the site stops being served" {
		t.Fatalf("frontend block = %+v", web)
	}
	if err := r.l.Confirm(context.Background(), s.PlanID); err != nil {
		t.Fatal(err)
	}
	if last := site.lastApply(); r.a.isApplied("d/orders") || len(last.Steps) != 1 || last.Steps[0].Action != "remove" {
		t.Fatalf("the confirmed pass did not apply both steps: site got %+v", last)
	}
}

// Describe gives no words of its own, like the static adapter, which has none.
func (siteAdapter) Describe(_ context.Context, _ string, s reconcile.Step) string { return s.Detail }

// Review of #117 (F1): a route the model dropped stops being served when the
// confirmed pass publishes, so the waiting status lists that too.
func TestWaitingStatusListsAPublishRemoval(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "orders"), node("web", "route.home"))
	r.l.Notify()
	r.settled(1)

	r.m.set() // both blocks removed
	r.l.Notify()
	s := r.wait("waiting", state(Waiting))
	web := blockOf(t, s, "web")
	if len(web.Steps) != 1 || web.Steps[0].Action != "publish" || web.Steps[0].Safety != "disruptive" || web.Steps[0].Description != "Stop serving the address" {
		t.Fatalf("frontend block = %+v", web)
	}
}
