package promote_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
	"github.com/lawzava/schematic/reconcile/promote"
	"github.com/lawzava/schematic/reconcile/sqlite"
)

// registry compiles every node into one "fake.thing" resource named after its
// config, plus a "route" resource for nodes of kind frontend.
type registry struct{}

func (registry) CompileNode(n compile.Node, _ compile.ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg struct {
		Name       string `json:"name"`
		Bad        bool   `json:"bad"`
		Incomplete string `json:"incomplete"`
	}
	_ = json.Unmarshal(n.Config, &cfg)
	if cfg.Bad {
		return nil, errors.New("this block cannot compile")
	}
	spec, _ := json.Marshal(map[string]any{"name": cfg.Name})
	out := []compile.Resource{{Key: n.ID + "/thing", Kind: "fake.thing", Owner: n.ID, Spec: spec, Incomplete: cfg.Incomplete}}
	if n.Kind == "logic" {
		for i := 0; i < 12; i++ {
			out = append(out, compile.Resource{Key: fmt.Sprintf("%s/step.%02d", n.ID, i), Kind: "logic.step", Owner: n.ID, Spec: spec})
		}
	}
	if n.Kind == "frontend" {
		rs, _ := json.Marshal(map[string]any{"pathPrefix": "/prod/" + n.Slug + "/", "site": n.ID + "/thing"})
		out = append(out, compile.Resource{Key: n.ID + "/route", Kind: "route", Owner: n.ID, Spec: rs})
	}
	return out, nil
}

// adapter keeps a set of things by key and plans create/drop steps. dropping
// is destructive; failOn makes Apply fail.
type adapter struct {
	mu     sync.Mutex
	things map[string]string
	failOn string
	calls  []string
}

func (a *adapter) Kinds() []string { return []string{"fake.thing"} }
func (a *adapter) Observe(context.Context, string) ([]compile.Resource, error) {
	return nil, nil
}
func (a *adapter) Plan(_ context.Context, env string, desired []compile.Resource) (reconcile.Plan, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := reconcile.Plan{Env: env, Steps: []reconcile.Step{}, Guard: "g"}
	want := map[string]string{}
	for _, r := range desired {
		var s struct{ Name string }
		_ = json.Unmarshal(r.Spec, &s)
		want[r.Key] = s.Name
		if have, ok := a.things[r.Key]; !ok {
			p.Steps = append(p.Steps, reconcile.Step{Key: r.Key, Action: "create_table", Safety: reconcile.Safe, Detail: "Create application table"})
		} else if have != s.Name {
			p.Steps = append(p.Steps, reconcile.Step{Key: r.Key, Action: "rename_table", Safety: reconcile.Safe, Detail: "Rename table by stable ID"})
		}
	}
	for k := range a.things {
		if _, ok := want[k]; !ok {
			p.Steps = append(p.Steps, reconcile.Step{Key: k, Action: "drop_table", Safety: reconcile.Destructive, Detail: "Remove owned application table"})
		}
	}
	return p, nil
}
func (a *adapter) Describe(_ context.Context, _ string, s reconcile.Step) string {
	if s.Action == "drop_table" {
		return "Drop table " + a.things[s.Key] + " (120 rows)"
	}
	return s.Detail
}
func (a *adapter) Apply(_ context.Context, env string, p reconcile.Plan, confirm bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if env != "prod" {
		return errors.New("wrong environment")
	}
	if p.Destructive() && !confirm {
		return errors.New("destructive plan needs confirmation")
	}
	for _, s := range p.Steps {
		a.calls = append(a.calls, s.Action+" "+s.Key)
		switch s.Action {
		case "drop_table":
			delete(a.things, s.Key)
		default:
			if a.failOn == s.Key {
				return errors.New("disk full")
			}
			a.things[s.Key] = "applied"
		}
	}
	return nil
}

// records is an in-memory generation store with the pointer rule of the model.
type records struct {
	mu      sync.Mutex
	gens    []promote.Gen
	models  map[int64]json.RawMessage
	current int64
	// currentErr, when set, is what Current returns.
	currentErr error
	// failCurrentAfterFinish makes Current fail once a generation finished.
	failCurrentAfterFinish error
}

func (r *records) Begin(_ context.Context, g promote.NewGen) (promote.Gen, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen := promote.Gen{ID: int64(len(r.gens) + 1), Seq: int64(len(r.gens) + 1), Revision: g.Revision, Hash: g.Hash, StackVersion: g.StackVersion, Status: "applying"}
	r.gens = append(r.gens, gen)
	if r.models == nil {
		r.models = map[int64]json.RawMessage{}
	}
	r.models[gen.ID] = g.Model
	return gen, nil
}
func (r *records) Finish(_ context.Context, id int64, applied bool, result string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := &r.gens[id-1]
	g.Result = result
	if applied {
		g.Status = "applied"
		r.current = id
	} else {
		g.Status = "failed"
	}
	if r.failCurrentAfterFinish != nil {
		r.currentErr = r.failCurrentAfterFinish
	}
	return nil
}
func (r *records) SetSnapshot(_ context.Context, id int64, ref string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gens[id-1].SnapshotRef = ref
	return nil
}
func (r *records) Get(_ context.Context, seq int64) (promote.Gen, json.RawMessage, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq < 1 || seq > int64(len(r.gens)) {
		return promote.Gen{}, nil, false, nil
	}
	return r.gens[seq-1], r.models[seq], true, nil
}
func (r *records) Next(context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return int64(len(r.gens) + 1), nil
}
func (r *records) Current(context.Context) (promote.Gen, json.RawMessage, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.currentErr != nil {
		return promote.Gen{}, nil, false, r.currentErr
	}
	if r.current == 0 {
		return promote.Gen{}, nil, false, nil
	}
	return r.gens[r.current-1], r.models[r.current], true, nil
}

type rig struct {
	t         *testing.T
	svc       *promote.Service
	ad        *adapter
	rec       *records
	nodes     []compile.Node
	revision  int64
	published []compile.ResourceGraph
	pubErr    error
	snap      *snapshots
	// check, when set, is Config.Check.
	check func(compile.ResourceGraph) []promote.Problem
}

func newRig(t *testing.T) *rig { t.Helper(); return newRigKeeping(t, 0) }

// newRigKeeping is a rig whose snapshot retention keeps the newest keep
// snapshots (0 is the default).
func newRigKeeping(t *testing.T, keep int) *rig {
	t.Helper()
	r := &rig{t: t, ad: &adapter{things: map[string]string{}}, rec: &records{}}
	r.snap = &snapshots{ad: r.ad}
	svc, err := promote.New(promote.Config{
		Project: "p1",
		Head: func(context.Context) (promote.Head, error) {
			raw, _ := json.Marshal(r.nodes)
			return promote.Head{Snapshot: compile.Snapshot{ProjectID: "p1", Revision: r.revision, Nodes: r.nodes, Registry: registry{}}, Hash: string(raw), Model: raw}, nil
		},
		Decode: func(model json.RawMessage, rev int64) (compile.Snapshot, error) {
			var nodes []compile.Node
			err := json.Unmarshal(model, &nodes)
			return compile.Snapshot{ProjectID: "p1", Revision: rev, Nodes: nodes, Registry: registry{}}, err
		},
		Stack:    compile.Stack{Version: compile.StackVersion},
		Adapters: []reconcile.Adapter{r.ad},
		Publish: func(_ context.Context, g compile.ResourceGraph) error {
			if r.pubErr != nil {
				return r.pubErr
			}
			r.published = append(r.published, g)
			return nil
		},
		Records:   r.rec,
		Snapshots: r.snap, SnapshotKeep: keep,
		Check: func(_ context.Context, g compile.ResourceGraph) []promote.Problem {
			if r.check == nil {
				return nil
			}
			return r.check(g)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.svc = svc
	return r
}

func (r *rig) add(id, kind, slug, name string) {
	r.nodes = append(r.nodes, compile.Node{ID: id, Kind: kind, Slug: slug, Config: json.RawMessage(`{"name":"` + name + `"}`)})
	r.revision++
}

func (r *rig) promote(confirmDestructive bool) promote.Gen {
	r.t.Helper()
	p, err := r.svc.Plan(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	g, err := r.svc.Confirm(context.Background(), p.ID, confirmDestructive)
	if err != nil {
		r.t.Fatalf("confirm: %v", err)
	}
	return g
}

// M5.1: the first promote applies in publish order, records generation 1 and
// moves the pointer; the plan is readable per block.
func TestFirstPromoteRecordsGenerationOne(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.add("n2", "frontend", "web", "site")
	p, err := r.svc.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == "" || p.Generation != 1 || p.From != 0 || p.Destructive || p.Empty {
		t.Fatalf("plan = %+v", p)
	}
	var descs []string
	for _, s := range p.Steps {
		descs = append(descs, s.Name+": "+s.Safety+": "+s.Description)
		if s.Reason == "" {
			t.Errorf("step %s has no reason", s.Key)
		}
	}
	got := strings.Join(descs, "\n")
	for _, want := range []string{"shop: safe: Create table orders", "web: safe: Add the address /prod/web/ of frontend web"} {
		if !strings.Contains(got, want) {
			t.Errorf("plan lacks %q:\n%s", want, got)
		}
	}
	if !strings.Contains(p.Text, "Block shop") {
		t.Errorf("text = %s", p.Text)
	}
	st, _ := r.svc.Status(context.Background())
	if !st.Differs || st.Current != nil {
		t.Fatalf("before: %+v", st)
	}
	g, err := r.svc.Confirm(context.Background(), p.ID, false)
	if err != nil || g.Status != "applied" || g.Seq != 1 {
		t.Fatalf("confirm = %+v %v", g, err)
	}
	if len(r.published) != 1 || len(r.ad.calls) != 2 {
		t.Fatalf("published %d, adapter calls %v", len(r.published), r.ad.calls)
	}
	st, _ = r.svc.Status(context.Background())
	if st.Differs || st.Current == nil || st.Current.Seq != 1 || st.State != promote.Applied {
		t.Fatalf("after: %+v", st)
	}
}

func rowCountService(t *testing.T, tweak func(*promote.Config)) (*promote.Service, *sql.DB, *records) {
	t.Helper()
	ctx := t.Context()
	a, err := sqlite.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	table := compile.Resource{Key: "d/orders", Kind: "sqlite.table", Owner: "d",
		Spec: json.RawMessage(`{"id":"orders","name":"orders","columns":[{"id":"n","name":"n","type":"INTEGER"}]}`)}
	create, err := a.Plan(ctx, "prod", []compile.Resource{table})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(ctx, "prod", create, false); err != nil {
		t.Fatal(err)
	}
	path, _ := a.DBPath("prod")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	rec := &records{}
	cfg := promote.Config{
		Project: "p", Records: rec, Stack: compile.Stack{Version: compile.StackVersion},
		Head: func(context.Context) (promote.Head, error) {
			return promote.Head{Snapshot: compile.Snapshot{ProjectID: "p", Revision: 1, Registry: registry{}}, Hash: "empty", Model: json.RawMessage(`[]`)}, nil
		},
		Adapters: []reconcile.Adapter{a},
		Publish:  func(context.Context, compile.ResourceGraph) error { return nil },
	}
	if tweak != nil {
		tweak(&cfg)
	}
	s, err := promote.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, db, rec
}

func TestM10ConfirmRejectsChangedRowCount(t *testing.T) {
	ctx := t.Context()
	s, db, rec := rowCountService(t, nil)
	p, err := s.Plan(ctx)
	if err != nil || !strings.Contains(p.Text, "Drop table orders (0 rows)") {
		t.Fatalf("plan = %s, %v", p.Text, err)
	}
	if _, err := db.Exec(`INSERT INTO orders VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Confirm(ctx, p.ID, true); !errors.Is(err, promote.ErrStale) || len(rec.gens) != 0 {
		t.Fatalf("confirm = %v, generations = %d", err, len(rec.gens))
	}
	fresh, err := s.Plan(ctx)
	if err != nil || !strings.Contains(fresh.Text, "Drop table orders (1 row)") {
		t.Fatalf("new plan = %s, %v", fresh.Text, err)
	}
	if g, err := s.Confirm(ctx, fresh.ID, true); err != nil || g.Status != "applied" {
		t.Fatalf("confirm = %+v, %v", g, err)
	}
}

type insertingSnapshot struct {
	*snapshots
	insert func()
}

func (s *insertingSnapshot) Snapshot(context.Context, string) (string, error) {
	if s.insert != nil {
		s.insert()
		s.insert = nil
	}
	return "", nil
}

type firstAdapter struct {
	*adapter
	after func()
}

type afterPreflight struct {
	*sqlite.Adapter
	insert func()
}

func (a *afterPreflight) Preflight(ctx context.Context, env string, p reconcile.Plan) error {
	if err := a.Adapter.Preflight(ctx, env, p); err != nil {
		return err
	}
	if a.insert != nil {
		a.insert()
		a.insert = nil
	}
	return nil
}

func (a *firstAdapter) Apply(ctx context.Context, env string, p reconcile.Plan, confirm bool) error {
	if err := a.adapter.Apply(ctx, env, p, confirm); err != nil {
		return err
	}
	if a.after != nil {
		a.after()
	}
	return nil
}

func TestM10CountChangesDuringConfirm(t *testing.T) {
	for _, window := range []string{"snapshot", "after first apply", "sqlite only"} {
		t.Run(window, func(t *testing.T) {
			ctx := t.Context()
			first := &firstAdapter{adapter: &adapter{things: map[string]string{"web/site": "site"}}}
			snap := &insertingSnapshot{snapshots: &snapshots{}}
			late := &afterPreflight{}
			s, db, rec := rowCountService(t, func(c *promote.Config) {
				c.Snapshots = snap
				if window == "sqlite only" {
					late.Adapter = c.Adapters[0].(*sqlite.Adapter)
					c.Adapters[0] = late
				} else {
					c.Adapters = append([]reconcile.Adapter{first}, c.Adapters...)
				}
			})
			insert := func() {
				if _, err := db.Exec(`INSERT INTO orders VALUES(1)`); err != nil {
					t.Fatal(err)
				}
			}
			switch window {
			case "after first apply":
				first.after = insert
			case "sqlite only":
				late.insert = insert
			default:
				snap.insert = insert
			}
			p, err := s.Plan(ctx)
			if err != nil {
				t.Fatal(err)
			}
			g, err := s.Confirm(ctx, p.ID, true)
			if len(rec.gens) != 1 || rec.gens[0].Status != "failed" || rec.current != 0 {
				t.Fatalf("records = %+v, current = %d", rec.gens, rec.current)
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM orders`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("orders = %d, %v", n, err)
			}
			if window == "after first apply" {
				if err != nil || len(first.calls) != 1 || !strings.Contains(g.Result, "Applied before the failure: fake.thing") {
					t.Fatalf("partial apply = %+v, %v", g, err)
				}
				return
			}
			if !errors.Is(err, promote.ErrStale) || len(first.calls) != 0 {
				t.Fatalf("confirm = %v, earlier adapter = %v", err, first.calls)
			}
			fresh, err := s.Plan(ctx)
			if err != nil || !strings.Contains(fresh.Text, "Drop table orders (1 row)") {
				t.Fatalf("fresh plan = %s, %v", fresh.Text, err)
			}
			if g, err := s.Confirm(ctx, fresh.ID, true); err != nil || g.Status != "applied" {
				t.Fatalf("retry = %+v, %v", g, err)
			}
		})
	}
}

func TestM10RollbackRejectsChangedCount(t *testing.T) {
	s, db, rec := rowCountService(t, func(c *promote.Config) {
		c.Decode = func(_ json.RawMessage, rev int64) (compile.Snapshot, error) {
			return compile.Snapshot{ProjectID: "p", Revision: rev, Registry: registry{}}, nil
		}
	})
	rec.gens = []promote.Gen{{ID: 1, Seq: 1, Status: "applied"}, {ID: 2, Seq: 2, Status: "applied"}}
	rec.current = 2
	p, err := s.PlanRollback(t.Context(), 1)
	if err != nil || !strings.Contains(p.Text, "Drop table orders (0 rows)") {
		t.Fatalf("rollback = %s, %v", p.Text, err)
	}
	if _, err := db.Exec(`INSERT INTO orders VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmRollback(t.Context(), 1, p.ID, true); !errors.Is(err, promote.ErrStale) || len(rec.gens) != 2 {
		t.Fatalf("rollback = %v, records = %+v", err, rec.gens)
	}
}

// A stale plan ID is rejected, and approving a plan approves exactly it.
func TestStalePlanIDIsRejected(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	p, _ := r.svc.Plan(context.Background())
	r.add("n2", "data", "crm", "contacts") // the model moved on
	if _, err := r.svc.Confirm(context.Background(), p.ID, false); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("confirm of an old plan = %v, want ErrStale", err)
	}
	if _, err := r.svc.Confirm(context.Background(), "", false); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("confirm of no plan = %v", err)
	}
	if _, err := r.svc.Confirm(context.Background(), "0123456789abcdef", false); !errors.Is(err, promote.ErrStale) {
		t.Fatalf("confirm of an unknown plan = %v", err)
	}
	if len(r.ad.calls) != 0 || len(r.rec.gens) != 0 {
		t.Fatalf("a rejected confirm applied %v / recorded %d generations", r.ad.calls, len(r.rec.gens))
	}
}

// M10 in prod: removing a block with rows is destructive and needs the
// explicit confirm on top of the plan ID.
func TestDestructivePlanNeedsExplicitConfirm(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	r.nodes, r.revision = nil, r.revision+1 // the block is removed
	p, err := r.svc.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || len(p.Steps) != 1 || p.Steps[0].Safety != "destructive" || p.Steps[0].Description != "Drop table applied (120 rows)" {
		t.Fatalf("plan = %+v", p)
	}
	if _, err := r.svc.Confirm(context.Background(), p.ID, false); !errors.Is(err, promote.ErrDestructiveUnconfirmed) {
		t.Fatalf("confirm without the destructive consent = %v", err)
	}
	if _, ok := r.ad.things["n1/thing"]; !ok || len(r.rec.gens) != 1 {
		t.Fatal("the table was dropped, or a generation was recorded, without consent")
	}
	g, err := r.svc.Confirm(context.Background(), p.ID, true)
	if err != nil || g.Status != "applied" || g.Seq != 2 {
		t.Fatalf("confirm = %+v %v", g, err)
	}
	if _, ok := r.ad.things["n1/thing"]; ok {
		t.Fatal("the confirmed plan did not drop the table")
	}
}

// A failed apply leaves the pointer on the previous generation and says what
// applied.
func TestFailedApplyLeavesThePointerOnThePreviousGeneration(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.promote(false)
	r.add("n2", "data", "crm", "contacts")
	r.ad.failOn = "n2/thing"
	g := r.promote(false)
	if g.Status != "failed" || g.Seq != 2 || !strings.Contains(g.Result, "disk full") || !strings.Contains(g.Result, "Nothing was applied") {
		t.Fatalf("generation = %+v", g)
	}
	st, _ := r.svc.Status(context.Background())
	if st.Current == nil || st.Current.Seq != 1 || st.State != promote.Failed || st.Last == nil || st.Last.Seq != 2 || !st.Differs {
		t.Fatalf("status = %+v", st)
	}
	if len(r.published) != 1 {
		t.Fatalf("publish ran %d times; the failed promote must not publish", len(r.published))
	}

	// A publish failure after the adapters applied names what applied.
	r.ad.failOn = ""
	r.pubErr = errors.New("caddy: reload failed")
	g = r.promote(false)
	if g.Status != "failed" || g.Seq != 3 || !strings.Contains(g.Result, "reload failed") || !strings.Contains(g.Result, "Applied before the failure: fake.thing") {
		t.Fatalf("generation = %+v", g)
	}
	st, _ = r.svc.Status(context.Background())
	if st.Current.Seq != 1 {
		t.Fatalf("pointer = %d, want 1", st.Current.Seq)
	}

	// The next promote starts from what prod holds and succeeds.
	r.pubErr = nil
	g = r.promote(false)
	if g.Status != "applied" || g.Seq != 4 {
		t.Fatalf("retry = %+v", g)
	}
}

// The ID of an unchanged plan never changes, however many resources of one
// block it removes (they are grouped into one line; the map they come from has
// no order).
func TestPlanIDIsDeterministicForARemovedLogicBlock(t *testing.T) {
	r := newRig(t)
	r.add("n1", "logic", "flow", "flow")
	r.promote(false)
	r.nodes, r.revision = nil, r.revision+1
	first, err := r.svc.Plan(context.Background())
	if err != nil || first.ID == "" || len(first.Steps) == 0 {
		t.Fatalf("plan = %+v %v", first, err)
	}
	for i := 0; i < 30; i++ {
		again, err := r.svc.Plan(context.Background())
		if err != nil || again.ID != first.ID {
			t.Fatalf("plan %d has id %q, want %q (%v)", i, again.ID, first.ID, err)
		}
	}
}

func TestHeadThatDoesNotCompileCannotBePromoted(t *testing.T) {
	r := newRig(t)
	r.nodes = append(r.nodes, compile.Node{ID: "n1", Kind: "data", Slug: "shop", Config: json.RawMessage(`{"bad":true}`)})
	p, err := r.svc.Plan(context.Background())
	if err != nil || len(p.Problems) != 1 || p.ID != "" {
		t.Fatalf("plan = %+v %v", p, err)
	}
	if _, err := r.svc.Confirm(context.Background(), "x", false); err == nil {
		t.Fatal("confirmed a plan that does not compile")
	}
}

// Restore re-applies the current generation after a start, without a new
// generation, and plans against prod as it is.
func TestRestoreRepublishesTheCurrentGeneration(t *testing.T) {
	r := newRig(t)
	r.add("n1", "frontend", "web", "site")
	r.promote(false)
	r.published = nil
	// A new process: same stores, a fresh service.
	r2 := newRig(t)
	r2.ad, r2.rec = r.ad, r.rec
	r2.nodes, r2.revision = r.nodes, r.revision
	svc, err := promote.New(promote.Config{
		Project: "p1", Head: func(context.Context) (promote.Head, error) { return promote.Head{}, nil },
		Decode: func(model json.RawMessage, rev int64) (compile.Snapshot, error) {
			var nodes []compile.Node
			err := json.Unmarshal(model, &nodes)
			return compile.Snapshot{ProjectID: "p1", Revision: rev, Nodes: nodes, Registry: registry{}}, err
		},
		Stack: compile.Stack{Version: compile.StackVersion}, Adapters: []reconcile.Adapter{r.ad},
		Publish: func(_ context.Context, g compile.ResourceGraph) error {
			r.published = append(r.published, g)
			return nil
		},
		Records: r.rec,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.published) != 1 || len(r.rec.gens) != 1 {
		t.Fatalf("published %d, generations %d", len(r.published), len(r.rec.gens))
	}
}

// Issue #113: a draft with an incomplete block (a table without a column) is
// refused for prod, naming each incomplete block. Prod never runs a model
// with a part left out.
func TestM26IncompleteDraftCannotBePromoted(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.nodes = append(r.nodes, compile.Node{ID: "n2", Kind: "data", Slug: "crm", Config: json.RawMessage(`{"name":"customers","incomplete":"Table \"customers\" needs a column."}`)})
	p, err := r.svc.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "" || len(p.Problems) != 1 || !p.Problems[0].Incomplete || p.Problems[0].Block != "n2" || p.Problems[0].Message != `Block "crm" is incomplete: Table "customers" needs a column.` {
		t.Fatalf("plan = %+v", p)
	}
	if p.Text != "The draft has incomplete blocks. Finish or delete them before you promote." {
		t.Fatalf("text = %q", p.Text)
	}
	if _, err := r.svc.Confirm(context.Background(), "x", false); !errors.Is(err, promote.ErrNotPromotable) {
		t.Fatalf("confirm = %v, want ErrNotPromotable", err)
	}
	if len(r.published) != 0 {
		t.Fatal("published an incomplete draft")
	}
}

// Issue #126: a draft whose code does not build (Config.Check) is refused for
// prod, naming the block, like an incomplete one; it is never published.
func TestM44CodeThatDoesNotBuildCannotBePromoted(t *testing.T) {
	r := newRig(t)
	r.add("n1", "logic", "report", "orders")
	r.check = func(g compile.ResourceGraph) []promote.Problem {
		if len(g.Resources) == 0 {
			t.Fatal("Check got an empty graph")
		}
		return []promote.Problem{{Block: "n1", Message: "Step build-report does not build: node.go:5:6: func main is not allowed"}}
	}
	p, err := r.svc.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "" || len(p.Problems) != 1 || p.Problems[0].Block != "n1" || !strings.Contains(p.Problems[0].Message, "node.go:5:6") {
		t.Fatalf("plan = %+v", p)
	}
	if p.Text != "The draft has code that does not build. Fix it before you promote." {
		t.Fatalf("text = %q", p.Text)
	}
	if _, err := r.svc.Confirm(context.Background(), "x", false); !errors.Is(err, promote.ErrNotPromotable) {
		t.Fatalf("confirm = %v, want ErrNotPromotable", err)
	}
	if len(r.published) != 0 {
		t.Fatal("published code that does not build")
	}
	// A failure of the server is worded as one (review of #126, F1).
	r.check = func(compile.ResourceGraph) []promote.Problem {
		return []promote.Problem{{Block: "n1", Message: "Step build-report could not be built right now (1 code builds are already waiting). Try again.", Temporary: true}}
	}
	if p, err = r.svc.Plan(context.Background()); err != nil || p.ID != "" || p.Text != "The code could not be built right now. Try again." {
		t.Fatalf("temporary plan = %+v, %v", p, err)
	}
	r.check = nil
	p, err = r.svc.Plan(context.Background())
	if err != nil || p.ID == "" || len(p.Problems) != 0 {
		t.Fatalf("fixed plan = %+v, %v", p, err)
	}
}

// Issue #117: the result counts the plan's steps, not the adapters that ran
// them.
func TestAppliedResultCountsPlanSteps(t *testing.T) {
	r := newRig(t)
	r.add("n1", "data", "shop", "orders")
	r.add("n2", "frontend", "web", "site")
	p, err := r.svc.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	g, err := r.svc.Confirm(context.Background(), p.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("Applied %d plan steps.", len(p.Steps)); len(p.Steps) != 3 || g.Result != want {
		t.Fatalf("result = %q, plan has %d steps", g.Result, len(p.Steps))
	}
}
