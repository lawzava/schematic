package loop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/compile/stacktest"
	"github.com/lawzava/schematic/reconcile"
)

// M5.3 and test M5: a binary upgrade changes nothing running. The draft keeps
// compiling with the stack it was pinned to when it first applied; a newer
// stack is offered with its own plan and applies on an explicit action.

// stackRegistry gives every node a thing for the adapter and a route whose
// prefix the pinned stack decides.
type stackRegistry struct{}

func (stackRegistry) CompileNode(n compile.Node, _ compile.ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	prefix := s.Settings.DraftPathPrefix
	if env.Name == "prod" {
		prefix = s.Settings.ProdPathPrefix
	}
	spec, _ := json.Marshal(map[string]any{"pathPrefix": prefix + "/" + n.Slug + "/"})
	return []compile.Resource{
		{Key: n.ID + "/thing", Kind: "fake.res", Owner: n.ID, Spec: json.RawMessage(`{}`)},
		{Key: n.ID + "/route", Kind: "route", Owner: n.ID, Spec: spec},
	}, nil
}

// pinStore is the draft environment's stored pin.
type pinStore struct {
	mu      sync.Mutex
	version string
	sets    []string
	revs    []int64
	failSet error
}

func (p *pinStore) Pinned(context.Context) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.version, p.version != "", nil
}

func (p *pinStore) SetPin(_ context.Context, version string, rev int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failSet != nil {
		return p.failSet
	}
	p.version = version
	p.sets = append(p.sets, version)
	p.revs = append(p.revs, rev)
	return nil
}

func (p *pinStore) current() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.version
}

// binary is one binary's draft loop over the world that survives an upgrade.
type stackWorld struct {
	t         *testing.T
	m         *model
	a         *fakeAdapter
	pin       *pinStore
	published []compile.ResourceGraph
}

func newStackWorld(t *testing.T) *stackWorld {
	t.Helper()
	w := &stackWorld{t: t, m: &model{}, a: newFake(), pin: &pinStore{}}
	w.m.set(compile.Node{ID: "n1", Kind: "frontend", KindVersion: 1, Slug: "shop", Config: json.RawMessage(`{}`)})
	return w
}

func (w *stackWorld) binary(newest compile.Stack) *Loop {
	w.t.Helper()
	l, err := New(Config{
		Project: "p",
		Snapshot: func(ctx context.Context) (compile.Snapshot, error) {
			s, err := w.m.snapshot(ctx)
			s.Registry = stackRegistry{}
			return s, err
		},
		Head:     w.m.head,
		Stack:    newest,
		Adapters: []reconcile.Adapter{w.a},
		Pin:      w.pin,
		Publish: func(_ context.Context, g compile.ResourceGraph) error {
			w.published = append(w.published, g)
			return nil
		},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return l
}

func (w *stackWorld) route() string {
	w.t.Helper()
	if len(w.published) == 0 {
		w.t.Fatal("nothing published")
	}
	for _, r := range w.published[len(w.published)-1].Resources {
		if r.Kind == "route" {
			return string(r.Spec)
		}
	}
	w.t.Fatal("no route published")
	return ""
}

func TestM5DraftPinsTheStackWhenItFirstApplies(t *testing.T) {
	w := newStackWorld(t)
	l := w.binary(compile.Current())
	ctx := context.Background()
	if len(w.pin.sets) != 0 {
		t.Fatal("pinned before the first apply")
	}
	l.runPass(ctx)
	if st := l.Status(); st.State != Applied || st.Stack != compile.StackVersion || st.UpgradeAvailable {
		t.Fatalf("status = %+v", st)
	}
	if len(w.pin.sets) != 1 || w.pin.sets[0] != compile.StackVersion || w.pin.revs[0] != 1 {
		t.Fatalf("pin writes = %v at %v", w.pin.sets, w.pin.revs)
	}
	l.runPass(ctx)
	if len(w.pin.sets) != 1 {
		t.Fatalf("the pin is written once, got %v", w.pin.sets)
	}
}

func TestM5DraftKeepsItsPinnedStackAfterTheBinaryUpgrade(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	ctx := context.Background()
	w.binary(old).runPass(ctx)
	if !strings.Contains(w.route(), `"/preview/shop/"`) || w.pin.current() != old.Version {
		t.Fatalf("older binary: route %s, pin %q", w.route(), w.pin.current())
	}
	applies := w.a.applyCount()

	l := w.binary(compile.Current()) // the new binary starts
	l.runPass(ctx)
	st := l.Status()
	if st.State != Applied || st.Stack != old.Version || st.StackCurrent != compile.StackVersion || !st.UpgradeAvailable {
		t.Fatalf("status = %+v", st)
	}
	if !strings.Contains(w.route(), `"/preview/shop/"`) {
		t.Fatalf("the new binary moved the draft to its stack: %s", w.route())
	}
	if w.a.applyCount() != applies || w.pin.current() != old.Version || len(w.pin.sets) != 1 {
		t.Fatalf("the binary upgrade changed the draft: applies %d to %d, pin %v", applies, w.a.applyCount(), w.pin.sets)
	}
	// A model change still compiles with the pin.
	w.m.set(compile.Node{ID: "n1", Kind: "frontend", KindVersion: 1, Slug: "store", Config: json.RawMessage(`{}`)})
	l.runPass(ctx)
	if !strings.Contains(w.route(), `"/preview/store/"`) {
		t.Fatalf("route after a model change = %s", w.route())
	}
}

func TestM5DraftUpgradePlan(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	ctx := context.Background()
	w.binary(old).runPass(ctx)
	l := w.binary(compile.Current())
	// Planning before this process applied anything is the same.
	up, err := l.UpgradePlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !up.Available || up.From != old.Version || up.To != compile.StackVersion || up.Empty || len(up.Problems) != 0 {
		t.Fatalf("plan = %+v", up)
	}
	var route *UpgradeStep
	for i, s := range up.Steps {
		if s.Key == "n1/route" {
			route = &up.Steps[i]
		}
	}
	if route == nil || route.Safety != "safe" || route.Block != "n1" || !strings.Contains(route.Description, "/draft/shop/") || !strings.Contains(route.Description, "/preview/shop/") {
		t.Fatalf("steps = %+v", up.Steps)
	}
	if !strings.Contains(up.Text, old.Version) || !strings.Contains(up.Text, compile.StackVersion) {
		t.Fatalf("text = %q", up.Text)
	}
	if w.pin.current() != old.Version || len(w.published) != 1 {
		t.Fatal("planning an upgrade changed the draft")
	}
	if st := l.Status(); st.Stack != old.Version || !st.UpgradeAvailable {
		t.Fatalf("status after planning = %+v", st)
	}
}

func TestM5DraftUpgradeAppliesAndRepins(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	ctx := context.Background()
	w.binary(old).runPass(ctx)
	l := w.binary(compile.Current())
	l.runPass(ctx)

	if err := l.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.route(), `"/draft/shop/"`) {
		t.Fatalf("route after the upgrade = %s", w.route())
	}
	if w.pin.current() != compile.StackVersion || w.pin.sets[len(w.pin.sets)-1] != compile.StackVersion {
		t.Fatalf("pin = %q after %v", w.pin.current(), w.pin.sets)
	}
	st := l.Status()
	if st.State != Applied || st.Stack != compile.StackVersion || st.UpgradeAvailable {
		t.Fatalf("status = %+v", st)
	}
	if up, err := l.UpgradePlan(ctx); err != nil || up.Available {
		t.Fatalf("plan after the upgrade = %+v %v", up, err)
	}
	if err := l.Upgrade(ctx); !errors.Is(err, ErrNoUpgrade) {
		t.Fatalf("second upgrade = %v", err)
	}
	// The pin survives a restart.
	again := w.binary(compile.Current())
	again.runPass(ctx)
	if st := again.Status(); st.Stack != compile.StackVersion || st.UpgradeAvailable {
		t.Fatalf("after restart = %+v", st)
	}
}

func TestM5DraftUpgradeKeepsPinWhenItCannotBeRecorded(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	ctx := context.Background()
	w.binary(old).runPass(ctx)
	l := w.binary(compile.Current())
	l.runPass(ctx)
	w.pin.failSet = errors.New("disk full")
	if err := l.Upgrade(ctx); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("upgrade = %v", err)
	}
	if st := l.Status(); st.Stack != old.Version || !strings.Contains(w.route(), `"/preview/shop/"`) {
		t.Fatalf("a failed pin write moved the draft: %+v", st)
	}
}

func TestM5DraftUnknownPinFailsClearly(t *testing.T) {
	w := newStackWorld(t)
	w.pin.version = "mvp9-v9"
	l := w.binary(compile.Current())
	l.runPass(context.Background())
	st := l.Status()
	if st.State != Failed || !strings.Contains(st.Message, "mvp9-v9") || st.UpgradeAvailable {
		t.Fatalf("status = %+v", st)
	}
	if len(w.published) != 0 || w.a.applyCount() != 0 {
		t.Fatal("applied with an unknown stack")
	}
	if _, err := l.UpgradePlan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := l.Upgrade(context.Background()); !errors.Is(err, ErrNoUpgrade) {
		t.Fatalf("upgrade from an unknown stack = %v", err)
	}
}

// A destructive confirmation belongs to the plan it was shown for: after the
// draft moves to a newer stack, the old plan ID is stale, even though the
// adapters plan the same steps (the stack only changes the published routes).
func TestM5DraftUpgradeInvalidatesAWaitingDestructiveApproval(t *testing.T) {
	old := stacktest.Register(t)
	w := newStackWorld(t)
	ctx := context.Background()
	shop := compile.Node{ID: "n1", Kind: "frontend", KindVersion: 1, Slug: "shop", Config: json.RawMessage(`{}`)}
	blog := compile.Node{ID: "n2", Kind: "frontend", KindVersion: 1, Slug: "blog", Config: json.RawMessage(`{}`)}
	w.m.set(shop, blog)
	w.binary(old).runPass(ctx)
	l := w.binary(compile.Current())
	l.runPass(ctx)
	w.m.set(shop) // n2 goes: a destructive drop waits
	l.runPass(ctx)
	waiting := l.Status()
	if waiting.State != Waiting || waiting.PlanID == "" {
		t.Fatalf("status = %+v", waiting)
	}
	if err := l.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	after := l.Status()
	if after.State != Waiting || after.PlanID == waiting.PlanID {
		t.Fatalf("the upgrade kept the old plan id: %+v", after)
	}
	if err := l.Confirm(ctx, waiting.PlanID); !errors.Is(err, ErrStale) {
		t.Fatalf("Confirm(old id) = %v, want ErrStale", err)
	}
	if !w.a.isApplied("n2/thing") {
		t.Fatal("a stale approval dropped the data")
	}
	if err := l.Confirm(ctx, after.PlanID); err != nil {
		t.Fatalf("Confirm(new id) = %v", err)
	}
	if w.a.isApplied("n2/thing") || !strings.Contains(w.route(), `"/draft/shop/"`) {
		t.Fatalf("the current plan did not apply: route %s", w.route())
	}
}

func TestPlanIDCoversTheStackAndThePublishedGraph(t *testing.T) {
	base := planID(1, nil, "stack-a", "graph-a")
	if planID(1, nil, "stack-a", "graph-a") != base {
		t.Fatal("not deterministic")
	}
	if planID(1, nil, "stack-b", "graph-a") == base || planID(1, nil, "stack-a", "graph-b") == base {
		t.Fatal("the stack or the graph is not in the plan id")
	}
}
