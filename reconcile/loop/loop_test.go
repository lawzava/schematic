package loop

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
	"github.com/lawzava/schematic/reconcile/sqlite"
)

// fakeRegistry compiles every node into the resources listed in its config:
// {"res":["name1","name2"]} becomes <node>/name1 ... of kind "fake.res"; a
// name starting with "route." becomes a resource of kind "route".
type fakeRegistry struct{}

func (fakeRegistry) CompileNode(n compile.Node, _ compile.ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg struct {
		Res  []string `json:"res"`
		Fail string   `json:"fail"`
		// Incomplete maps a resource name to what it misses; Deps lists the
		// keys a resource name depends on; Data names data-bearing ones.
		Incomplete map[string]string   `json:"incomplete"`
		Deps       map[string][]string `json:"deps"`
		Data       []string            `json:"data"`
		// Spec, when set, is every resource's spec, so a test can change one.
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	if cfg.Fail != "" {
		return nil, errors.New(cfg.Fail)
	}
	var out []compile.Resource
	for _, r := range cfg.Res {
		kind := "fake.res"
		if strings.HasPrefix(r, "alt.") {
			kind = "fake.alt"
		}
		if strings.HasPrefix(r, "route.") {
			kind = "route"
		}
		res := compile.Resource{Key: n.ID + "/" + r, Kind: kind, Owner: n.ID, Spec: json.RawMessage(`{}`),
			DependsOn: cfg.Deps[r], Incomplete: cfg.Incomplete[r]}
		if len(cfg.Spec) > 0 {
			res.Spec = cfg.Spec
		}
		if slices.Contains(cfg.Data, r) {
			res.Safety = &compile.Safety{DataBearing: true}
		}
		out = append(out, res)
	}
	return out, nil
}

func node(id string, res ...string) compile.Node {
	cfg, _ := json.Marshal(map[string]any{"res": res})
	return compile.Node{ID: id, Kind: "k", KindVersion: 1, Slug: id, Config: cfg}
}

// fakeAdapter plans one step per desired resource it has not applied, plus a
// destructive drop for every applied resource that is no longer desired.
type fakeAdapter struct {
	kind      string
	mu        sync.Mutex
	applied   map[string]bool
	applies   []applyCall
	failApply error
	failPlan  error
	onApply   func() // runs at the start of a destructive Apply, before it changes anything
	// planErrs and applyErrs fail single resources the way the static
	// adapter does: the other resources plan and apply, and the call returns
	// reconcile.ResourceErrors.
	planErrs, applyErrs map[string]error
}

type applyCall struct {
	Env     string
	Steps   []reconcile.Step
	Confirm bool
}

func newFake() *fakeAdapter { return newFakeKind("fake.res") }
func newFakeKind(kind string) *fakeAdapter {
	return &fakeAdapter{kind: kind, applied: map[string]bool{}}
}

func (f *fakeAdapter) Kinds() []string { return []string{f.kind} }
func (f *fakeAdapter) Observe(context.Context, string) ([]compile.Resource, error) {
	return nil, nil
}
func (f *fakeAdapter) Plan(_ context.Context, env string, desired []compile.Resource) (reconcile.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := reconcile.Plan{Env: env, Steps: []reconcile.Step{}, Guard: "g"}
	if f.failPlan != nil {
		return p, f.failPlan
	}
	want := map[string]bool{}
	failed := reconcile.ResourceErrors{}
	for _, r := range desired {
		want[r.Key] = true
		if err := f.planErrs[r.Key]; err != nil {
			failed[r.Key] = err
			continue
		}
		if !f.applied[r.Key] {
			p.Steps = append(p.Steps, reconcile.Step{Key: r.Key, Action: "create", Safety: reconcile.Safe})
		}
	}
	var gone []string
	for k := range f.applied {
		if !want[k] {
			gone = append(gone, k)
		}
	}
	slices.Sort(gone)
	for _, k := range gone {
		p.Steps = append(p.Steps, reconcile.Step{Key: k, Action: "drop", Safety: reconcile.Destructive, SQL: []string{"DROP " + k}})
	}
	if len(failed) > 0 {
		return p, failed
	}
	return p, nil
}
func (f *fakeAdapter) Apply(_ context.Context, env string, p reconcile.Plan, confirm bool) error {
	f.mu.Lock()
	hook := f.onApply
	f.mu.Unlock()
	if hook != nil && p.Destructive() {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, applyCall{env, slices.Clone(p.Steps), confirm})
	if p.Destructive() && !confirm {
		return errors.New("destructive without confirmation")
	}
	if f.failApply != nil {
		return f.failApply
	}
	failed := reconcile.ResourceErrors{}
	for _, s := range p.Steps {
		if err := f.applyErrs[s.Key]; err != nil {
			failed[s.Key] = err
			continue
		}
		if s.Action == "drop" {
			delete(f.applied, s.Key)
		} else {
			f.applied[s.Key] = true
		}
	}
	if len(failed) > 0 {
		return failed
	}
	return nil
}
func (f *fakeAdapter) Describe(_ context.Context, _ string, s reconcile.Step) string {
	return "Drop " + s.Key
}
func (f *fakeAdapter) applyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applies)
}
func (f *fakeAdapter) lastApply() applyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applies[len(f.applies)-1]
}
func (f *fakeAdapter) isApplied(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applied[key]
}
func (f *fakeAdapter) set(fn func(*fakeAdapter)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// model is a mutable stand-in for the model store.
type model struct {
	mu    sync.Mutex
	nodes []compile.Node
	rev   int64
	reads int
	// after, when set, runs once after each snapshot is read (outside the lock).
	after func()
}

func (m *model) set(nodes ...compile.Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes, m.rev = nodes, m.rev+1
}
func (m *model) head(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rev, nil
}
func (m *model) snapshot(context.Context) (compile.Snapshot, error) {
	snap, after := m.read()
	if after != nil {
		after()
	}
	return snap, nil
}
func (m *model) read() (compile.Snapshot, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	return compile.Snapshot{ProjectID: "p", Revision: m.rev, Nodes: slices.Clone(m.nodes), Registry: fakeRegistry{}}, m.after
}
func (m *model) readCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

type rig struct {
	t       *testing.T
	m       *model
	a       *fakeAdapter
	b       *fakeAdapter // second adapter, kind fake.alt
	l       *Loop
	pubs    chan compile.ResourceGraph
	pubErr  error
	events  []Status
	evMu    sync.Mutex
	stopped chan struct{}
	bar     testBarrier
	// onChange, when set, sees every status before it is recorded.
	onChange atomic.Pointer[func(Status)]
}

// testBarrier stands in for api.Live's write gate: the loop pauses writes
// exclusively, a model write takes it shared.
type testBarrier struct{ mu sync.RWMutex }

func (b *testBarrier) pause(_ context.Context, fn func() error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fn()
}

// write runs fn the way a model write does: it waits while writes are paused.
func (b *testBarrier) write(fn func()) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	fn()
}

func newRig(t *testing.T, debounce time.Duration, tweak ...func(*Config)) *rig {
	t.Helper()
	r := &rig{t: t, m: &model{}, a: newFake(), b: newFakeKind("fake.alt"), pubs: make(chan compile.ResourceGraph, 64), stopped: make(chan struct{})}
	cfg := Config{
		Project:   "p",
		Snapshot:  r.m.snapshot,
		Head:      r.m.head,
		RetryBase: 20 * time.Millisecond,
		RetryMax:  80 * time.Millisecond,
		Stack:     compile.Stack{Version: compile.StackVersion},
		Adapters:  []reconcile.Adapter{r.a, r.b},
		Publish: func(_ context.Context, g compile.ResourceGraph) error {
			r.pubs <- g
			return r.pubErr
		},
		Debounce: debounce,
		Barrier:  r.bar.pause,
		OnChange: func(s Status) {
			if h := r.onChange.Load(); h != nil {
				(*h)(s)
			}
			r.evMu.Lock()
			r.events = append(r.events, s)
			r.evMu.Unlock()
		},
	}
	for _, fn := range tweak {
		fn(&cfg)
	}
	l, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.l = l
	ctx, cancel := context.WithCancel(context.Background())
	go func() { l.Run(ctx); close(r.stopped) }()
	t.Cleanup(func() { cancel(); <-r.stopped })
	return r
}

func (r *rig) states() []State {
	r.evMu.Lock()
	defer r.evMu.Unlock()
	var out []State
	for _, e := range r.events {
		out = append(out, e.State)
	}
	return out
}

// wait polls until the status satisfies ok.
func (r *rig) wait(what string, ok func(Status) bool) Status {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := r.l.Status()
		if ok(s) {
			return s
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s; status = %+v", what, s)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func state(s State) func(Status) bool { return func(st Status) bool { return st.State == s } }

// settled is the applied status that follows a change to the model.
func (r *rig) settled(rev int64) Status {
	r.t.Helper()
	return r.wait(fmt.Sprintf("applied at revision %d", rev), func(s Status) bool { return s.State == Applied && s.Revision == rev })
}

func blockOf(t *testing.T, s Status, id string) Block {
	t.Helper()
	for _, b := range s.Blocks {
		if b.ID == id {
			return b
		}
	}
	t.Fatalf("no block %q in %+v", id, s.Blocks)
	return Block{}
}

// M2.6: a burst of semantic changes is one draft generation.
func TestM26DebounceCoalescesBurst(t *testing.T) {
	r := newRig(t, 60*time.Millisecond)
	r.settled(0) // initial pass over the empty model
	base := r.m.readCount()

	r.m.set(node("d", "t1"))
	for i := 0; i < 10; i++ {
		r.l.Notify()
		time.Sleep(5 * time.Millisecond)
	}
	r.settled(1)
	time.Sleep(150 * time.Millisecond) // a stray second pass would show up now
	if got := r.m.readCount() - base; got != 1 {
		t.Fatalf("snapshots read for the burst = %d, want 1", got)
	}
	if got := r.a.applyCount(); got != 1 {
		t.Fatalf("applies = %d, want 1", got)
	}
}

func TestM26DraftOnlyAndStatusTransitions(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.settled(0)
	r.m.set(node("d", "t1"), node("f", "route.main"))
	r.l.Notify()
	s := r.settled(1)
	if got := r.a.lastApply().Env; got != "draft" {
		t.Fatalf("env = %q, want draft", got)
	}
	if blockOf(t, s, "d").State != Applied || blockOf(t, s, "f").State != Applied {
		t.Fatalf("status = %+v", s)
	}
	seen := r.states()
	for _, want := range []State{Pending, Applying, Applied} {
		if !slices.Contains(seen, want) {
			t.Fatalf("states seen %v lack %q", seen, want)
		}
	}
	var g compile.ResourceGraph
	for len(r.pubs) > 0 {
		g = <-r.pubs
	}
	if g.Environment != "draft" || len(g.Resources) != 2 {
		t.Fatalf("published graph = %+v", g)
	}
}

func TestM10DraftRowCountChangeWaitsForNewApproval(t *testing.T) {
	a, err := sqlite.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	table := compile.Resource{Key: "d/orders", Kind: "sqlite.table", Owner: "d",
		Spec: json.RawMessage(`{"id":"orders","name":"orders","columns":[{"id":"n","name":"n","type":"INTEGER"}]}`)}
	create, err := a.Plan(t.Context(), Env, []compile.Resource{table})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(t.Context(), Env, create, false); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, time.Millisecond, func(c *Config) { c.Adapters = []reconcile.Adapter{a} })
	old := r.wait("drop", state(Waiting))
	path, _ := a.DBPath(Env)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO orders VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	if err := r.l.Confirm(t.Context(), old.PlanID); !errors.Is(err, ErrStale) {
		t.Fatalf("old approval: %v", err)
	}
	fresh := r.l.Status()
	if fresh.State != Waiting || fresh.PlanID == old.PlanID || blockOf(t, fresh, "d").Steps[0].Description != "Drop table orders (1 row)" {
		t.Fatalf("replacement plan: %+v", fresh)
	}
	if err := r.l.Confirm(t.Context(), fresh.PlanID); err != nil || r.l.Status().State != Applied {
		t.Fatalf("fresh approval: %v, %+v", err, r.l.Status())
	}
}

// M10 in draft: a destructive step pauses; nothing is dropped until the user
// confirms the exact plan.
func TestM10DraftDestructivePausesUntilConfirm(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "orders"))
	r.l.Notify()
	r.settled(1)
	pubsBefore := len(r.pubs)

	r.m.set(node("d")) // the table is removed
	r.l.Notify()
	s := r.wait("waiting", state(Waiting))
	if s.PlanID == "" {
		t.Fatal("waiting status has no plan id")
	}
	b := blockOf(t, s, "d")
	if b.State != Waiting || len(b.Steps) != 1 || b.Steps[0].Description != "Drop d/orders" || b.Steps[0].Action != "drop" {
		t.Fatalf("block = %+v", b)
	}
	time.Sleep(60 * time.Millisecond)
	if !r.a.isApplied("d/orders") {
		t.Fatal("table dropped before confirmation")
	}
	if got := r.a.applyCount(); got != 1 {
		t.Fatalf("applies = %d while waiting, want only the create", got)
	}
	if len(r.pubs) != pubsBefore {
		t.Fatal("published a graph while a destructive plan waits")
	}

	if err := r.l.Confirm(context.Background(), "stale-id"); !errors.Is(err, ErrStale) {
		t.Fatalf("Confirm(stale) = %v, want ErrStale", err)
	}
	if !r.a.isApplied("d/orders") {
		t.Fatal("a stale confirmation dropped the table")
	}

	if err := r.l.Confirm(context.Background(), s.PlanID); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	if r.a.isApplied("d/orders") {
		t.Fatal("table still present after confirmation")
	}
	last := r.a.lastApply()
	if !last.Confirm || last.Env != "draft" {
		t.Fatalf("last apply = %+v", last)
	}
	if st := r.l.Status(); st.State != Applied || st.PlanID != "" {
		t.Fatalf("status after confirm = %+v", st)
	}
	if err := r.l.Confirm(context.Background(), s.PlanID); !errors.Is(err, ErrStale) {
		t.Fatalf("second Confirm = %v, want ErrStale", err)
	}
}

// A model edit while waiting replaces the plan; the old id no longer works.
func TestM10ConfirmRejectsPlanThatChanged(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "a", "b"))
	r.l.Notify()
	r.settled(1)
	r.m.set(node("d", "a")) // drop b
	r.l.Notify()
	first := r.wait("waiting", state(Waiting))
	r.m.set(node("d")) // drop a as well: a different destructive set
	r.l.Notify()
	second := r.wait("new plan", func(s Status) bool { return s.State == Waiting && s.PlanID != first.PlanID })
	if err := r.l.Confirm(context.Background(), first.PlanID); !errors.Is(err, ErrStale) {
		t.Fatalf("Confirm(old) = %v, want ErrStale", err)
	}
	if !r.a.isApplied("d/a") || !r.a.isApplied("d/b") {
		t.Fatal("old confirmation dropped something")
	}
	if len(blockOf(t, second, "d").Steps) != 2 {
		t.Fatalf("new plan steps = %+v", blockOf(t, second, "d").Steps)
	}
}

func TestCompileProblemsFailTheBlockAndApplyNothing(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "t"))
	r.l.Notify()
	r.settled(1)
	applies := r.a.applyCount()

	bad := node("d")
	bad.Config = json.RawMessage(`{"fail":"Table needs a column."}`)
	r.m.set(bad)
	r.l.Notify()
	s := r.wait("failed", state(Failed))
	b := blockOf(t, s, "d")
	if b.State != Failed || b.Message != "Table needs a column." {
		t.Fatalf("block = %+v", b)
	}
	if r.a.applyCount() != applies || !r.a.isApplied("d/t") {
		t.Fatal("a compile problem must never prune or apply")
	}
}

func TestApplyFailureIsRecordedPerBlockAndSkipsPublish(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.settled(0)
	for len(r.pubs) > 0 {
		<-r.pubs
	}
	r.a.set(func(f *fakeAdapter) { f.failApply = errors.New("disk full") })
	r.m.set(node("d", "t"), node("other"))
	r.l.Notify()
	s := r.wait("failed", state(Failed))
	if b := blockOf(t, s, "d"); b.State != Failed || !strings.Contains(b.Message, "disk full") {
		t.Fatalf("block = %+v", b)
	}
	if len(r.pubs) != 0 {
		t.Fatal("published after a failed apply")
	}
}

func TestPlanFailureIsRecorded(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.settled(0)
	r.a.set(func(f *fakeAdapter) { f.failPlan = errors.New("table name orders is already occupied") })
	r.m.set(node("d", "t"))
	r.l.Notify()
	s := r.wait("failed", state(Failed))
	if b := blockOf(t, s, "d"); b.State != Failed || !strings.Contains(b.Message, "already occupied") {
		t.Fatalf("block = %+v", b)
	}
}

func TestPublishFailureFailsTheRouteOwner(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.settled(0)
	r.pubErr = fmt.Errorf("caddy: address in use")
	r.m.set(node("d", "t"), node("f", "route.main"))
	r.l.Notify()
	s := r.wait("failed", state(Failed))
	if b := blockOf(t, s, "f"); b.State != Failed || !strings.Contains(b.Message, "address in use") {
		t.Fatalf("block f = %+v", b)
	}
	if b := blockOf(t, s, "d"); b.State != Applied {
		t.Fatalf("block d = %+v", b)
	}
}

func TestChangeAfterApplyRunsAnotherPass(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.settled(0)
	r.m.set(node("d", "a"))
	r.l.Notify()
	r.settled(1)
	r.m.set(node("d", "a", "b"))
	r.l.Notify()
	r.l.Notify()
	r.settled(2)
	if !r.a.isApplied("d/b") {
		t.Fatal("second pass did not apply")
	}
}

func TestNewValidatesConfig(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New accepted an empty config")
	}
}

func (m *model) setAfter(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.after = fn
}

func (f *fakeAdapter) applySnapshot() []applyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.applies)
}

// P1 review: the model changes between Confirm's snapshot and the apply (the
// table is restored). The confirmation must not drop anything, and the loop
// plans again from the new model.
func TestM10ConfirmAbortsWhenModelChangesBeforeApply(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "orders"))
	r.l.Notify()
	r.settled(1)
	r.m.set(node("d"))
	r.l.Notify()
	w := r.wait("waiting", state(Waiting))

	var once sync.Once
	// Restored mid-Confirm, after Confirm's snapshot and before the barrier:
	// the write lands first, so the head check sees it.
	r.m.setAfter(func() { once.Do(func() { r.bar.write(func() { r.m.set(node("d", "orders")) }) }) })
	err := r.l.Confirm(context.Background(), w.PlanID)
	r.m.setAfter(nil)
	if !errors.Is(err, ErrStale) {
		t.Fatalf("Confirm = %v, want ErrStale", err)
	}
	if !r.a.isApplied("d/orders") {
		t.Fatal("the table was dropped after the model restored it")
	}
	for _, c := range r.a.applySnapshot() {
		if c.Confirm {
			t.Fatalf("a confirmed apply ran: %+v", c)
		}
	}
}

// Round 3 review: the head check and the destructive apply run with model
// writes paused. A write attempted as the destructive apply starts (from the
// Applying status callback) waits until the apply finished, then lands.
func TestM10WritesWaitWhileTheDestructiveApplyRuns(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "orders"))
	r.l.Notify()
	r.settled(1)
	r.m.set(node("d"))
	r.l.Notify()
	w := r.wait("waiting", state(Waiting))

	var mu sync.Mutex
	var order []string
	log := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, s)
	}
	var once sync.Once
	landed := make(chan struct{})
	hook := func(s Status) {
		if s.State != Applying {
			return
		}
		once.Do(func() {
			go r.bar.write(func() {
				log("write")
				r.m.set(node("d", "orders")) // the user restores the table
				close(landed)
			})
		})
	}
	r.onChange.Store(&hook)
	r.a.set(func(f *fakeAdapter) {
		f.onApply = func() {
			time.Sleep(80 * time.Millisecond) // the write is queued behind the barrier
			log("apply")
		}
	})
	if err := r.l.Confirm(context.Background(), w.PlanID); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	select {
	case <-landed:
	case <-time.After(3 * time.Second):
		t.Fatal("the paused write never landed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "apply" || order[1] != "write" {
		t.Fatalf("order = %v, want the destructive apply, then the write", order)
	}
}

// P2 review: the plan id covers the whole plan, so a changed safe step
// invalidates an approval.
func TestM10ConfirmRejectsOldIDAfterASafeStepChanged(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.m.set(node("d", "orders"))
	r.l.Notify()
	r.settled(1)
	r.m.set(node("d"))
	r.l.Notify()
	w := r.wait("waiting", state(Waiting))

	r.m.set(node("d", "extra")) // a safe create joins the destructive drop
	// No Notify: Confirm itself plans again and must see the difference.
	if err := r.l.Confirm(context.Background(), w.PlanID); !errors.Is(err, ErrStale) {
		t.Fatalf("Confirm(old id) = %v, want ErrStale", err)
	}
	if !r.a.isApplied("d/orders") || r.a.isApplied("d/extra") {
		t.Fatal("a stale approval applied something")
	}
}

func TestPlanIDCoversGuardsAndSafeSteps(t *testing.T) {
	drop := reconcile.Step{Key: "d/a", Action: "drop", Safety: reconcile.Destructive, SQL: []string{"DROP"}}
	mk := func(rev int64, guard string, extra ...reconcile.Step) string {
		p := reconcile.Plan{Guard: guard, Steps: append([]reconcile.Step{drop}, extra...)}
		return planID(rev, []adapterPlan{{plan: p}})
	}
	base := mk(1, "g")
	if mk(1, "g") != base {
		t.Fatal("plan id is not deterministic")
	}
	for name, other := range map[string]string{
		"revision": mk(2, "g"),
		"guard":    mk(1, "g2"),
		"safe":     mk(1, "g", reconcile.Step{Key: "d/b", Action: "create"}),
	} {
		if other == base {
			t.Errorf("changing the %s did not change the plan id", name)
		}
	}
}

// With two adapters, a failure of the second leaves the first applied. The
// failure is recorded, nothing is published, and a retry pass runs without a
// model change; once the adapter heals the draft publishes.
func TestApplyFailureRetriesAndEventuallyPublishes(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	r.settled(0)
	for len(r.pubs) > 0 {
		<-r.pubs
	}
	r.b.set(func(f *fakeAdapter) { f.failApply = errors.New("fetch failed") })
	r.m.set(node("d", "x", "alt.y"))
	r.l.Notify()
	s := r.wait("failed", state(Failed))
	if b := blockOf(t, s, "d"); b.State != Failed || !strings.Contains(b.Message, "fetch failed") {
		t.Fatalf("block = %+v", b)
	}
	if len(r.pubs) != 0 {
		t.Fatal("published after a failed apply")
	}
	// Let a few retries fail, then heal.
	r.wait("retries", func(Status) bool { return r.b.applyCount() >= 3 })
	r.b.set(func(f *fakeAdapter) { f.failApply = nil })
	r.settled(1)
	if !r.a.isApplied("d/x") || !r.b.isApplied("d/alt.y") {
		t.Fatal("not everything applied after the retry")
	}
	if len(r.pubs) == 0 {
		t.Fatal("no publish after the retry succeeded")
	}
	// The first adapter applied once: its retry passes planned nothing.
	if got := r.a.applyCount(); got != 1 {
		t.Fatalf("first adapter applies = %d, want 1", got)
	}
}

func TestRetryBackoffDoublesToTheCap(t *testing.T) {
	d := time.Duration(0)
	want := []time.Duration{2, 4, 8, 16, 32, 60, 60, 60}
	for i, w := range want {
		d = nextBackoff(d, 2*time.Second, 60*time.Second)
		if d != w*time.Second {
			t.Fatalf("step %d backoff = %v, want %v", i, d, w*time.Second)
		}
	}
}

// Compile problems wait for a model change: retrying cannot fix them.
func TestCompileProblemsAreNotRetried(t *testing.T) {
	r := newRig(t, 10*time.Millisecond)
	bad := node("d")
	bad.Config = json.RawMessage(`{"fail":"nope"}`)
	r.m.set(bad)
	r.l.Notify()
	r.wait("failed", state(Failed))
	base := r.m.readCount()
	time.Sleep(200 * time.Millisecond) // many retry periods
	if got := r.m.readCount() - base; got != 0 {
		t.Fatalf("%d passes ran for a compile problem", got)
	}
}
