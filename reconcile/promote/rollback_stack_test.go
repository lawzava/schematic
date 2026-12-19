package promote_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/compile/stacktest"
	"github.com/lawzava/schematic/reconcile/promote"
)

// M5.2 with M5.3: a plan ID is bound to the kind of promotion. A rollback
// approval cannot be taken for a promote, nor a promote approval for a
// rollback, even when both plans have the same model and the same steps.
func TestRollbackAndPromotePlanIDsAreBoundToTheirKind(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.add("n1", "data", "shop", "orders")
	r.promote(false) // generation 1
	r.add("n2", "data", "crm", "contacts")
	r.promote(false) // generation 2
	// The draft goes back to exactly generation 1's model: the promote plan and
	// the rollback plan to generation 1 now have the same revision, hash and steps.
	r.nodes, r.revision = r.nodes[:1], r.rec.gens[0].Revision

	pp, err := r.svc.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rp, err := r.svc.PlanRollback(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if pp.Hash != rp.Hash || pp.Revision != rp.Revision || len(pp.Steps) != len(rp.Steps) || !pp.Destructive || !rp.Destructive {
		t.Fatalf("setup: the two plans should only differ by kind: %+v vs %+v", pp, rp)
	}
	if pp.ID == rp.ID {
		t.Fatal("a promote plan and a rollback plan share an ID")
	}
	gens := len(r.rec.gens)
	if _, err := r.svc.Confirm(ctx, rp.ID, true); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("a rollback ID confirmed as a promote: %v", err)
	}
	if _, err := r.svc.ConfirmRollback(ctx, 1, pp.ID, true); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("a promote ID confirmed as a rollback: %v", err)
	}
	if len(r.rec.gens) != gens {
		t.Fatalf("a rejected confirm recorded a generation: %d", len(r.rec.gens))
	}
	if _, ok := r.ad.things["n2/thing"]; !ok {
		t.Fatal("a rejected confirm removed the table")
	}
}

// The ID of a rollback also names its target generation.
func TestRollbackPlanIDNamesItsTarget(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.add("n1", "data", "shop", "orders")
	r.promote(false) // generation 1
	r.promote(false) // generation 2: same model, nothing changes
	r.promote(false) // generation 3
	p1, err1 := r.svc.PlanRollback(ctx, 1)
	p2, err2 := r.svc.PlanRollback(ctx, 2)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if p1.ID == p2.ID {
		t.Fatalf("rollbacks to different generations with the same model share an ID %s", p1.ID)
	}
	if _, err := r.svc.ConfirmRollback(ctx, 2, p1.ID, true); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("a rollback ID approved another target: %v", err)
	}
}

// A rollback compiles generation N with the stack N recorded, and the new
// generation records it, so the pin moves back with the model.
func TestRollbackUsesTheTargetGenerationsStack(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	ctx := context.Background()
	r.promoteOld(old) // generation 1 on the older stack
	svc := r.binary(compile.Current())
	if err := svc.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	up, ok, err := svc.PlanUpgrade(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if g, err := svc.Confirm(ctx, up.ID, false); err != nil || g.StackVersion != compile.StackVersion {
		t.Fatalf("upgrade = %+v %v", g, err)
	}
	if !strings.Contains(r.lastRoute(), `"/prod/shop/"`) {
		t.Fatalf("setup: route = %s", r.lastRoute())
	}

	p, err := svc.PlanRollback(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.StackVersion != old.Version || p.StackFrom != "" || p.RollbackTo != 1 || len(p.Problems) != 0 {
		t.Fatalf("rollback plan = %+v", p)
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), "pin") {
		t.Fatalf("the plan does not say the stack pin moves back: %v", p.Notes)
	}
	g, err := svc.ConfirmRollback(ctx, 1, p.ID, false)
	if err != nil || g.Status != "applied" || g.Seq != 3 || g.StackVersion != old.Version {
		t.Fatalf("rollback = %+v %v", g, err)
	}
	if !strings.Contains(r.lastRoute(), `"/live/shop/"`) {
		t.Fatalf("the rolled back route was not compiled with the older stack: %s", r.lastRoute())
	}
	st, _ := svc.Status(ctx)
	if st.StackVersion != old.Version || !st.UpgradeAvailable {
		t.Fatalf("status = %+v", st)
	}
}

// A rollback to a generation whose stack this binary no longer defines is
// refused with a clear message, and nothing is applied.
func TestRollbackRefusedWhenTheTargetsStackIsGone(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	ctx := context.Background()
	r.promoteOld(old)
	svc := r.binary(compile.Current())
	if err := svc.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	up, _, _ := svc.PlanUpgrade(ctx)
	if _, err := svc.Confirm(ctx, up.ID, false); err != nil {
		t.Fatal(err)
	}
	r.rec.gens[0].StackVersion = "mvp9-v9" // a stack nobody defines
	published := len(r.published)
	_, err := svc.PlanRollback(ctx, 1)
	if !errors.Is(err, promote.ErrNotRollbackable) || !strings.Contains(err.Error(), "mvp9-v9") || !strings.Contains(err.Error(), "no longer supports") {
		t.Fatalf("PlanRollback = %v", err)
	}
	if _, err := svc.ConfirmRollback(ctx, 1, "0123456789abcdef", true); !errors.Is(err, promote.ErrNotRollbackable) {
		t.Fatalf("ConfirmRollback = %v", err)
	}
	if len(r.rec.gens) != 2 || len(r.published) != published {
		t.Fatalf("a refused rollback recorded %d generations, published %d", len(r.rec.gens), len(r.published)-published)
	}
}

// publishCounter is a Snapshotter that notes how many publishes had happened
// when it ran.
type publishCounter struct {
	r      *stackRig
	atCall []int
}

func (p *publishCounter) Snapshot(_ context.Context, label string) (string, error) {
	p.atCall = append(p.atCall, len(p.r.published))
	return "/data/snapshots/prod/" + label, nil
}
func (p *publishCounter) Prune(context.Context, int, []string) (promote.SnapshotUse, error) {
	return promote.SnapshotUse{}, nil
}

// The pre-promote snapshot runs before a stack upgrade promote applies too.
func TestUpgradePromoteTakesASnapshotFirst(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	sn := &publishCounter{r: r}
	r.snapshots = sn
	ctx := context.Background()
	r.promoteOld(old)
	svc := r.binary(compile.Current())
	if err := svc.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(r.published)
	up, ok, err := svc.PlanUpgrade(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	g, err := svc.Confirm(ctx, up.ID, false)
	if err != nil || g.Status != "applied" || g.StackVersion != compile.StackVersion {
		t.Fatalf("upgrade = %+v %v", g, err)
	}
	if len(sn.atCall) != 2 || sn.atCall[1] != before {
		t.Fatalf("snapshots ran at publish counts %v, want the upgrade's at %d (before it published)", sn.atCall, before)
	}
	if g.SnapshotRef != "/data/snapshots/prod/g00000002" {
		t.Fatalf("snapshot ref = %q", g.SnapshotRef)
	}
	if len(r.published) != before+1 {
		t.Fatalf("publishes = %d", len(r.published))
	}
}
