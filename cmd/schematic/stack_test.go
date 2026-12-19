package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/compile/stacktest"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/loop"
)

// M5.3 and test M5, end to end: a binary upgrade changes nothing running. The
// older binary here is the test-only stack (route prefixes /preview and
// /live); the new one defines the current stack (/draft and /prod).

func (e *draftEnv) planStatus() map[string]any {
	e.t.Helper()
	code, st := e.send("GET", e.planURL(""), nil)
	if code != 200 {
		e.t.Fatalf("plan status = %d %v", code, st)
	}
	return st
}

func (e *draftEnv) status(code int, want int, what string, out map[string]any) {
	e.t.Helper()
	if code != want {
		e.t.Fatalf("%s = %d %v", what, code, out)
	}
}

func (e *draftEnv) expectGet(url string, want int) {
	e.t.Helper()
	// A request that lands during a Caddy reload can see its connection
	// closed (EOF). Retry transport errors briefly; any response must have
	// the wanted status.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != want {
				e.t.Fatalf("GET %s = %d, want %d", url, resp.StatusCode, want)
			}
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("GET %s: %v", url, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// reopen restarts the server on the same data directory as another binary.
func reopen(t *testing.T, s *draftEnv, more ...runOption) *draftEnv {
	t.Helper()
	dir := s.dir
	s.ui.Close()
	s.app.close()
	addr := freePort(t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	for _, o := range more {
		o(&opts)
	}
	b, err := newApp(context.Background(), config{DataDir: dir, AppsAddr: addr, GoCache: sharedGoCache()}, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	select {
	case <-b.prod.ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the prod restore never finished")
	}
	if b.prod.restoreErr != nil {
		t.Fatal(b.prod.restoreErr)
	}
	e := &draftEnv{t: t, app: b, dir: dir, apps: "http://" + addr, ui: httptest.NewServer(b.handler)}
	t.Cleanup(e.ui.Close)
	e.waitFor("the draft to apply", 10*time.Second, func() bool { return b.draft.loop.Status().State == "applied" })
	return e
}

func TestM5BinaryUpgradeChangesNothingUntilAStackUpgradeIsPromoted(t *testing.T) {
	old := stacktest.Register(t)

	// The older binary builds and promotes the shop.
	e := newDraftEnvWith(t, nil, withStack(old))
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	e.apply(model.EdgeConnect{From: res.IDs[1], FromPort: "data-api", To: res.IDs[0], ToPort: "data-api", Config: []byte(`{"mode":"readwrite"}`)})
	(&prodShop{draftEnv: e}).draftApplied()
	e.promote()
	e.expectGet(e.apps+"/preview/web/", 200)
	e.expectGet(e.apps+"/live/web/", 200)
	st := e.planStatus()
	if st["stack"] != old.Version || st["upgradeAvailable"] != nil {
		t.Fatalf("older binary: plan status = %v", st)
	}
	oldGens := e.draftGenerations()
	for _, g := range oldGens {
		if g.StackVersion != old.Version {
			t.Fatalf("draft generations = %+v", oldGens)
		}
	}

	// The new binary starts on the same data.
	n := reopen(t, e)
	n.expectGet(n.apps+"/preview/web/", 200)
	n.expectGet(n.apps+"/live/web/", 200)
	n.expectGet(n.apps+"/draft/web/", 404)
	n.expectGet(n.apps+"/prod/web/", 404)
	if st := n.planStatus(); st["state"] != "applied" || st["stack"] != old.Version || st["stackCurrent"] != compile.StackVersion || st["upgradeAvailable"] != true {
		t.Fatalf("draft plan status = %v", st)
	}
	ps := n.promoteStatus()
	if ps["stackVersion"] != old.Version || ps["stackCurrent"] != compile.StackVersion || ps["upgradeAvailable"] != true || ps["differs"] != false {
		t.Fatalf("promote status = %v", ps)
	}
	// Both plans are empty: nothing running changes.
	if plan := n.promotePlan(); plan["empty"] != true || plan["stackVersion"] != old.Version {
		t.Fatalf("prod plan after the binary upgrade = %v", plan)
	}

	// The upgrade is offered with its own plans.
	code, up := n.send("GET", n.planURL("/upgrade"), nil)
	steps, _ := up["steps"].([]any)
	if code != 200 || up["available"] != true || up["from"] != old.Version || up["to"] != compile.StackVersion || len(steps) == 0 || up["empty"] != false {
		t.Fatalf("draft upgrade plan = %d %v", code, up)
	}
	code, pup := n.send("POST", n.apiURL("/promote/plan"), map[string]any{"upgrade": true})
	psteps, _ := pup["steps"].([]any)
	if code != 200 || pup["stackFrom"] != old.Version || pup["stackVersion"] != compile.StackVersion || len(psteps) == 0 || pup["empty"] != false {
		t.Fatalf("prod upgrade plan = %d %v", code, pup)
	}
	// Reading the plans changed nothing.
	n.expectGet(n.apps+"/live/web/", 200)
	n.expectGet(n.apps+"/preview/web/", 200)

	// Only a user may upgrade the draft.
	code, out := n.send("POST", n.planURL("/upgrade"), map[string]any{"actor": model.Actor{Type: model.ActorLLM}})
	n.status(code, 403, "upgrade by an LLM", out)

	// The draft upgrades on an explicit action; prod stays where it is.
	code, out = n.send("POST", n.planURL("/upgrade"), map[string]any{"actor": testUser})
	n.status(code, 200, "draft upgrade", out)
	n.waitFor("the draft to apply on the new stack", 10*time.Second, func() bool {
		s := n.app.draft.loop.Status()
		return s.State == "applied" && s.Stack == compile.StackVersion
	})
	n.expectGet(n.apps+"/draft/web/", 200)
	n.expectGet(n.apps+"/preview/web/", 404)
	n.expectGet(n.apps+"/live/web/", 200)
	n.expectGet(n.apps+"/prod/web/", 404)
	if st := n.planStatus(); st["upgradeAvailable"] != nil || st["stack"] != compile.StackVersion {
		t.Fatalf("draft plan status after the upgrade = %v", st)
	}
	if ps := n.promoteStatus(); ps["upgradeAvailable"] != true || ps["stackVersion"] != old.Version {
		t.Fatalf("the draft upgrade reached prod: %v", ps)
	}
	if code, out = n.send("POST", n.planURL("/upgrade"), map[string]any{"actor": testUser}); code != 409 || out["code"] != "no_upgrade" {
		t.Fatalf("second draft upgrade = %d %v", code, out)
	}
	// The restart recorded nothing (the model did not change); the upgrade
	// recorded one generation on the new stack.
	gens := n.draftGenerations()
	if len(gens) != len(oldGens)+1 || gens[len(gens)-1].StackVersion != compile.StackVersion || gens[len(gens)-2].StackVersion != old.Version {
		t.Fatalf("draft generations = %+v", gens)
	}

	// Prod upgrades only through a promote of the upgrade plan.
	_, pup = n.send("POST", n.apiURL("/promote/plan"), map[string]any{"upgrade": true})
	code, out = n.promoteConfirm(pup, false)
	gen, _ := out["generation"].(map[string]any)
	if code != 200 || gen["status"] != "applied" || gen["seq"] != float64(2) || gen["stackVersion"] != compile.StackVersion {
		t.Fatalf("upgrade promote = %d %v", code, out)
	}
	n.expectGet(n.apps+"/prod/web/", 200)
	n.expectGet(n.apps+"/live/web/", 404)
	if ps := n.promoteStatus(); ps["upgradeAvailable"] != nil && ps["upgradeAvailable"] != false || ps["stackVersion"] != compile.StackVersion {
		t.Fatalf("promote status after the upgrade = %v", ps)
	}
	if plan := n.promotePlan(); plan["empty"] != true {
		t.Fatalf("prod plan after the upgrade = %v", plan)
	}
	_, list := n.send("GET", n.apiURL("/generations?env=prod"), nil)
	if g, _ := list["generations"].([]any); len(g) != 2 || g[0].(map[string]any)["stackVersion"] != compile.StackVersion || g[1].(map[string]any)["stackVersion"] != old.Version {
		t.Fatalf("prod generations = %v", list)
	}

	// Another restart keeps both environments on the new stack.
	m := reopen(t, n)
	m.expectGet(m.apps+"/prod/web/", 200)
	m.expectGet(m.apps+"/draft/web/", 200)
	if st := m.planStatus(); st["stack"] != compile.StackVersion || st["upgradeAvailable"] != nil {
		t.Fatalf("draft plan status after a restart = %v", st)
	}
}

// A draft that never applied pins the newest stack when it first applies.
func TestM5FirstApplyPinsTheDraft(t *testing.T) {
	e := newDraftEnv(t)
	e.waitFor("the first apply", 10*time.Second, func() bool { return e.app.draft.loop.Status().State == "applied" })
	e.waitFor("the pin", 5*time.Second, func() bool {
		g, ok, err := e.app.store.CurrentGeneration(context.Background(), e.app.project, "draft")
		return err == nil && ok && g.StackVersion == compile.StackVersion && g.Status == model.GenerationApplied
	})
	if st := e.planStatus(); st["stack"] != compile.StackVersion {
		t.Fatalf("plan status = %v", st)
	}
}

// M5.3 and section 6.3, end to end: a draft stack upgrade whose pass waits on
// a destructive step records no generation and queues no commit. Once the
// step is confirmed and applied, one generation records the new stack with
// the plan that pass applied, and the upgrade survives a restart.
func TestM5DraftUpgradeRecordsItsGenerationOnlyWhenItApplies(t *testing.T) {
	old := stacktest.Register(t)
	e := newDraftEnvWith(t, nil, withStack(old))
	res := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)})
	e.draftApplied()
	n := reopen(t, e)
	n.nextID = e.nextID // idempotency keys stay unique across the restart
	n.apply(model.NodeConfigure{ID: res.IDs[0], Patch: tablesConfig()})
	n.waitFor("the drop to wait", 10*time.Second, func() bool { return n.app.draft.loop.Status().State == "waiting" })
	before := n.draftGenerations()

	code, out := n.send("POST", n.planURL("/upgrade"), map[string]any{"actor": testUser})
	n.status(code, 200, "draft upgrade", out)
	st := n.app.draft.loop.Status()
	if st.State != "waiting" || st.Stack != old.Version || !st.UpgradePending || st.UpgradeTarget != compile.StackVersion {
		t.Fatalf("status after the upgrade = %+v", st)
	}
	if ps := n.planStatus(); ps["stack"] != old.Version || ps["upgradePending"] != true || ps["upgradeTarget"] != compile.StackVersion {
		t.Fatalf("plan status while the upgrade waits = %v", ps)
	}
	if gens := n.draftGenerations(); len(gens) != len(before) {
		t.Fatalf("a waiting upgrade recorded %+v", gens[len(before):])
	}

	code, out = n.send("POST", n.planURL("/confirm"), map[string]any{"planId": st.PlanID, "actor": testUser})
	n.status(code, 200, "confirm", out)
	n.draftApplied()
	gens := n.draftGenerations()
	if len(gens) != len(before)+1 {
		t.Fatalf("draft generations = %+v, want one more than %d", gens, len(before))
	}
	g := gens[len(gens)-1]
	if g.StackVersion != compile.StackVersion || g.Revision != n.head() || g.Status != model.GenerationApplied ||
		!strings.Contains(g.Plan, "Upgrade the stack from "+old.Version+" to "+compile.StackVersion+".") ||
		!strings.Contains(g.Plan, "[destructive] Drop table orders") || !strings.HasPrefix(g.Result, "Applied ") {
		t.Fatalf("upgrade generation = %+v", g)
	}
	n.generationCommit("draft", g.Seq)

	m := reopen(t, n)
	if st := m.planStatus(); st["stack"] != compile.StackVersion || st["upgradeAvailable"] != nil {
		t.Fatalf("plan status after a restart = %v", st)
	}
	if gens := m.draftGenerations(); len(gens) != len(before)+1 {
		t.Fatalf("the restart recorded %+v", gens[len(before)+1:])
	}
}

// A draft generation whose recording failed is recorded later with the model
// that pass applied, even after the loop read a newer model (an upgrade plan
// or the next pass reads the head).
func TestDraftPinRecordsTheKeptSnapshotAfterAFailure(t *testing.T) {
	store, err := model.Open(filepath.Join(t.TempDir(), modelFile))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	p, err := store.CreateProject(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	add := func(rev int64, slug string) {
		t.Helper()
		if _, err := store.Apply(ctx, model.Change{ProjectID: p.ID, BaseRevision: rev, IdempotencyKey: slug, Actor: testUser,
			Ops: []model.Op{model.NodeAdd{Kind: "data", Slug: slug, Config: json.RawMessage(`{}`)}}}); err != nil {
			t.Fatal(err)
		}
	}
	pin := &draftPin{store: store, project: p.ID}
	add(0, "one")
	applied, err := pin.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	pass := loop.AppliedPass{Revision: 1, StackVersion: compile.StackVersion, Plan: "Draft applies revision 1.", Result: "Applied 1 step(s)."}
	if err := pin.Applied(gone, pass); err == nil {
		t.Fatal("recording with a cancelled context succeeded")
	}
	add(1, "two")
	if _, err := pin.snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pin.Applied(ctx, pass); err != nil {
		t.Fatal(err)
	}
	g, ok, err := store.CurrentGeneration(ctx, p.ID, envDraft)
	if err != nil || !ok || g.Revision != 1 || g.SemanticHash != applied.Hash() || g.Plan != pass.Plan || g.Result != pass.Result {
		t.Fatalf("draft generation = %+v %v %v", g, ok, err)
	}
}
