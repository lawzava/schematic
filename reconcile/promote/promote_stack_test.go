package promote_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/compile/stacktest"
	"github.com/lawzava/schematic/reconcile"
	"github.com/lawzava/schematic/reconcile/promote"
)

// M5.3 and test M5 (docs/block-catalog-and-model.md section 6.4): a binary
// upgrade changes nothing running. Prod keeps compiling with the stack its
// current generation recorded; a newer stack is offered with its own plan and
// reaches prod only through a promote.

// stackRegistry compiles a frontend into a thing and a route whose prefix the
// pinned stack decides, like the real frontend kind.
type stackRegistry struct{}

func (stackRegistry) CompileNode(n compile.Node, _ compile.ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	prefix := s.Settings.DraftPathPrefix
	if env.Name == "prod" {
		prefix = s.Settings.ProdPathPrefix
	}
	// The fake adapter records every applied thing under the name "applied",
	// so a thing with that name plans no step once it exists.
	spec, _ := json.Marshal(map[string]any{"name": "applied"})
	rs, _ := json.Marshal(map[string]any{"pathPrefix": prefix + "/" + n.Slug + "/", "site": n.ID + "/thing"})
	return []compile.Resource{
		{Key: n.ID + "/thing", Kind: "fake.thing", Owner: n.ID, Spec: spec},
		{Key: n.ID + "/route", Kind: "route", Owner: n.ID, Spec: rs},
	}, nil
}

// stackRig is what survives a binary upgrade (the adapter's world and the
// generation records) plus the services each binary builds on it.
type stackRig struct {
	t         *testing.T
	ad        *adapter
	rec       *records
	nodes     []compile.Node
	published []compile.ResourceGraph
	// reg compiles the nodes; nil means stackRegistry.
	reg compile.Registry
	// snapshots, when set, is the pre-promote snapshotter of every binary.
	snapshots promote.Snapshotter
}

func newStackRig(t *testing.T) *stackRig {
	t.Helper()
	r := &stackRig{t: t, ad: &adapter{things: map[string]string{}}, rec: &records{}}
	r.nodes = []compile.Node{{ID: "n1", Kind: "frontend", Slug: "shop", Config: json.RawMessage(`{}`)}}
	return r
}

func (r *stackRig) registry() compile.Registry {
	if r.reg != nil {
		return r.reg
	}
	return stackRegistry{}
}

// flatRegistry compiles the same resources whatever the stack: a stack upgrade
// then changes no step, only the pin.
type flatRegistry struct{}

func (flatRegistry) CompileNode(n compile.Node, m compile.ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	s.Settings = compile.Settings{DraftPathPrefix: "/d", ProdPathPrefix: "/p"}
	return stackRegistry{}.CompileNode(n, m, s, env)
}

// binary builds the promotion service of a binary whose newest stack is s.
func (r *stackRig) binary(s compile.Stack) *promote.Service {
	r.t.Helper()
	snap := func(rev int64, nodes []compile.Node) compile.Snapshot {
		return compile.Snapshot{ProjectID: "p1", Revision: rev, Nodes: nodes, Registry: r.registry()}
	}
	svc, err := promote.New(promote.Config{
		Project: "p1",
		Head: func(context.Context) (promote.Head, error) {
			raw, _ := json.Marshal(r.nodes)
			return promote.Head{Snapshot: snap(1, r.nodes), Hash: string(raw), Model: raw}, nil
		},
		Decode: func(model json.RawMessage, rev int64) (compile.Snapshot, error) {
			var nodes []compile.Node
			err := json.Unmarshal(model, &nodes)
			return snap(rev, nodes), err
		},
		Stack:    s,
		Adapters: []reconcile.Adapter{r.ad},
		Publish: func(_ context.Context, g compile.ResourceGraph) error {
			r.published = append(r.published, g)
			return nil
		},
		Records:   r.rec,
		Snapshots: r.snapshots,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return svc
}

func (r *stackRig) lastRoute() string {
	r.t.Helper()
	g := r.published[len(r.published)-1]
	for _, res := range g.Resources {
		if res.Kind == "route" {
			return string(res.Spec)
		}
	}
	r.t.Fatal("no route published")
	return ""
}

// promoteOld promotes the first generation with the older stack, as a binary
// that only knew it did.
func (r *stackRig) promoteOld(old compile.Stack) {
	r.t.Helper()
	svc := r.binary(old)
	p, err := svc.Plan(context.Background())
	if err != nil || p.StackVersion != old.Version {
		r.t.Fatalf("plan = %+v, %v", p, err)
	}
	g, err := svc.Confirm(context.Background(), p.ID, false)
	if err != nil || g.Status != "applied" || g.StackVersion != old.Version {
		r.t.Fatalf("first promote = %+v, %v", g, err)
	}
	if !strings.Contains(r.lastRoute(), `"/live/shop/"`) {
		r.t.Fatalf("older stack route = %s", r.lastRoute())
	}
}

// M5: the new binary restores prod with its pinned stack, and prod's plan is
// empty until a stack upgrade is promoted.
func TestM5BinaryUpgradeLeavesProdPlanEmpty(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	r.promoteOld(old)

	svc := r.binary(compile.Current())
	if err := svc.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.lastRoute(), `"/live/shop/"`) {
		t.Fatalf("restore moved prod to the new stack: %s", r.lastRoute())
	}
	p, err := svc.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Empty || len(p.Steps) != 0 || p.StackVersion != old.Version || p.StackFrom != "" {
		t.Fatalf("prod plan after the binary upgrade = %+v", p)
	}
	st, _ := svc.Status(context.Background())
	if st.StackVersion != old.Version || st.StackCurrent != compile.StackVersion || !st.UpgradeAvailable || st.Differs {
		t.Fatalf("status = %+v", st)
	}
}

func TestM5UpgradeAvailableHasItsOwnPlan(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	r.promoteOld(old)
	svc := r.binary(compile.Current())
	if err := svc.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	up, ok, err := svc.PlanUpgrade(context.Background())
	if err != nil || !ok {
		t.Fatalf("PlanUpgrade = %+v %v %v", up, ok, err)
	}
	if up.Empty || up.StackVersion != compile.StackVersion || up.StackFrom != old.Version || !strings.HasPrefix(up.ID, "upgrade:") {
		t.Fatalf("upgrade plan = %+v", up)
	}
	var route *promote.Step
	for i, s := range up.Steps {
		if s.Action == "publish" && s.Key == "n1/route" {
			route = &up.Steps[i]
		}
	}
	if route == nil || !strings.Contains(route.Description, "/prod/shop/") {
		t.Fatalf("the plan does not word the route change: %+v", up.Steps)
	}
	for _, want := range []string{old.Version, compile.StackVersion} {
		if !strings.Contains(up.Text, want) {
			t.Errorf("plan text lacks %q: %s", want, up.Text)
		}
	}
	plain, _ := svc.Plan(context.Background())
	if plain.ID == up.ID {
		t.Fatal("the pinned plan and the upgrade plan share an ID")
	}
	// Asking for the plan changes nothing.
	if g, _, _, _ := r.rec.Current(context.Background()); g.Seq != 1 || len(r.published) != 2 {
		t.Fatalf("planning changed prod: gen %d, publishes %d", g.Seq, len(r.published))
	}
}

// Prod upgrades only through promote, and the generation records it.
func TestM5ProdUpgradesOnlyThroughPromote(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	r.promoteOld(old)
	svc := r.binary(compile.Current())
	ctx := context.Background()
	if err := svc.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	// An ordinary promote keeps the pin.
	plain, _ := svc.Plan(ctx)
	g, err := svc.Confirm(ctx, plain.ID, false)
	if err != nil || g.Seq != 2 || g.StackVersion != old.Version {
		t.Fatalf("ordinary promote = %+v %v", g, err)
	}
	if !strings.Contains(r.lastRoute(), `"/live/shop/"`) {
		t.Fatalf("an ordinary promote changed the stack: %s", r.lastRoute())
	}

	up, ok, err := svc.PlanUpgrade(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	g, err = svc.Confirm(ctx, up.ID, false)
	if err != nil || g.Status != "applied" || g.Seq != 3 || g.StackVersion != compile.StackVersion {
		t.Fatalf("upgrade promote = %+v %v", g, err)
	}
	if !strings.Contains(r.lastRoute(), `"/prod/shop/"`) {
		t.Fatalf("route after the upgrade = %s", r.lastRoute())
	}
	cur, _, _, _ := r.rec.Current(ctx)
	if cur.Seq != 3 || cur.StackVersion != compile.StackVersion {
		t.Fatalf("current generation = %+v", cur)
	}
	st, _ := svc.Status(ctx)
	if st.UpgradeAvailable || st.StackVersion != compile.StackVersion {
		t.Fatalf("status after the upgrade = %+v", st)
	}
	if after, _ := svc.Plan(ctx); !after.Empty || after.StackVersion != compile.StackVersion {
		t.Fatalf("plan after the upgrade = %+v", after)
	}
	if _, ok, _ := svc.PlanUpgrade(ctx); ok {
		t.Fatal("an upgrade is still offered after it was promoted")
	}
	// A later restart restores the generation with the stack it recorded.
	again := r.binary(compile.Current())
	if err := again.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.lastRoute(), `"/prod/shop/"`) {
		t.Fatalf("restore after the upgrade = %s", r.lastRoute())
	}
}

// An approval is bound to the kind of promotion, the stacks and the generation
// prod runs: replaying the exact upgrade confirmation after it applied is
// stale, even when the upgrade changed no step and the draft head is the same.
func TestM5UpgradeConfirmationCannotBeReplayed(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	r.reg = flatRegistry{}
	r.promoteOldFlat(old)
	svc := r.binary(compile.Current())
	ctx := context.Background()
	if err := svc.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	up, ok, err := svc.PlanUpgrade(ctx)
	if err != nil || !ok || !up.Empty {
		t.Fatalf("upgrade plan = %+v %v %v", up, ok, err)
	}
	if plain, _ := svc.Plan(ctx); plain.ID == up.ID {
		t.Fatal("the pinned plan and the upgrade plan share an ID")
	}
	if g, err := svc.Confirm(ctx, up.ID, false); err != nil || g.Status != "applied" || g.StackVersion != compile.StackVersion {
		t.Fatalf("upgrade = %+v %v", g, err)
	}
	// Nothing changed since, so the ordinary plan has the same steps and head.
	ordinary, _ := svc.Plan(ctx)
	if ordinary.ID == up.ID {
		t.Fatal("the ordinary plan after the upgrade has the upgrade plan's ID")
	}
	if _, err := svc.Confirm(ctx, up.ID, false); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("replayed upgrade confirmation = %v, want ErrStale", err)
	}
	if cur, _, _, _ := r.rec.Current(ctx); cur.Seq != 2 {
		t.Fatalf("the replay promoted: generation %d", cur.Seq)
	}
	// The same holds for an ordinary promotion that changed nothing.
	if _, err := svc.Confirm(ctx, ordinary.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Confirm(ctx, ordinary.ID, false); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("replayed ordinary confirmation = %v, want ErrStale", err)
	}
}

func (r *stackRig) promoteOldFlat(old compile.Stack) {
	r.t.Helper()
	svc := r.binary(old)
	p, err := svc.Plan(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	if g, err := svc.Confirm(context.Background(), p.ID, false); err != nil || g.Status != "applied" {
		r.t.Fatalf("first promote = %+v, %v", g, err)
	}
}

func TestM5UpgradePlanGoesStale(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	r.promoteOld(old)
	svc := r.binary(compile.Current())
	ctx := context.Background()
	if err := svc.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	up, _, _ := svc.PlanUpgrade(ctx)
	r.nodes = append(r.nodes, compile.Node{ID: "n2", Kind: "frontend", Slug: "blog", Config: json.RawMessage(`{}`)})
	if _, err := svc.Confirm(ctx, up.ID, false); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("confirm of a stale upgrade plan = %v", err)
	}
	if cur, _, _, _ := r.rec.Current(ctx); cur.Seq != 1 {
		t.Fatalf("a stale plan moved prod to generation %d", cur.Seq)
	}
}

func TestM5FirstPromotePinsCurrentStack(t *testing.T) {
	r := newStackRig(t)
	svc := r.binary(compile.Current())
	ctx := context.Background()
	if _, ok, err := svc.PlanUpgrade(ctx); ok || err != nil {
		t.Fatalf("an unpromoted prod offers an upgrade: %v %v", ok, err)
	}
	p, _ := svc.Plan(ctx)
	g, err := svc.Confirm(ctx, p.ID, false)
	if err != nil || g.StackVersion != compile.StackVersion {
		t.Fatalf("%+v %v", g, err)
	}
	st, _ := svc.Status(ctx)
	if st.UpgradeAvailable || st.StackVersion != compile.StackVersion || st.StackCurrent != compile.StackVersion {
		t.Fatalf("status = %+v", st)
	}
}

// A binary that does not know the pin (a downgrade) says so; it offers no
// upgrade and promotes nothing.
func TestM5UnknownPinIsAClearProblem(t *testing.T) {
	old := stacktest.Register(t)
	r := newStackRig(t)
	r.promoteOld(old)
	// The old definition is gone with this test's cleanup; simulate a binary
	// without it by pinning a version nobody defines.
	r.rec.gens[0].StackVersion = "mvp9-v9"
	svc := r.binary(compile.Current())
	ctx := context.Background()
	p, err := svc.Plan(ctx)
	if err != nil || len(p.Problems) == 0 || !strings.Contains(p.Problems[0].Message, "mvp9-v9") {
		t.Fatalf("plan = %+v %v", p, err)
	}
	st, _ := svc.Status(ctx)
	if st.UpgradeAvailable {
		t.Fatalf("status offers an upgrade from an unknown stack: %+v", st)
	}
	if _, ok, _ := svc.PlanUpgrade(ctx); ok {
		t.Fatal("an upgrade plan from an unknown stack")
	}
}
