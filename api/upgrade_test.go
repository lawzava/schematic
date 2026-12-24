package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/lawzava/schematic/reconcile/loop"
	"github.com/lawzava/schematic/reconcile/promote"
)

// M5.3: the stack upgrade is offered with its own plan. The draft upgrades on
// an explicit user action; prod only through a promote of the upgrade plan.

type fakeUpgradePlan struct {
	fakePlan
	plan     loop.UpgradePlan
	upgrades int
	upErr    error
}

func (f *fakeUpgradePlan) UpgradePlan(context.Context) (loop.UpgradePlan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.plan, nil
}

func (f *fakeUpgradePlan) Upgrade(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upgrades++
	return f.upErr
}

func (e *env) upgradeServer(p PlanSource) *httptest.Server { return e.planServer(p) }

func TestM53GetDraftUpgradePlan(t *testing.T) {
	e := newEnv(t)
	f := &fakeUpgradePlan{fakePlan: fakePlan{status: loop.Status{Project: e.project, Env: "draft", State: loop.Applied, Stack: "old", StackCurrent: "new", UpgradeAvailable: true}},
		plan: loop.UpgradePlan{Available: true, Project: e.project, From: "old", To: "new", Steps: []loop.UpgradeStep{{Block: "n1", Key: "n1/route", Action: "publish", Safety: "safe", Description: "Move the address /a/ to /b/"}}}}
	srv := e.upgradeServer(f)
	base := srv.URL + "/api/projects/" + e.project
	code, body := doJSON(t, "GET", base+"/plan", "")
	if code != 200 || body["stack"] != "old" || body["stackCurrent"] != "new" || body["upgradeAvailable"] != true {
		t.Fatalf("GET plan = %d %v", code, body)
	}
	code, body = doJSON(t, "GET", base+"/plan/upgrade", "")
	if code != 200 || body["available"] != true || body["from"] != "old" || body["to"] != "new" {
		t.Fatalf("GET upgrade = %d %v", code, body)
	}
	if steps, _ := body["steps"].([]any); len(steps) != 1 {
		t.Fatalf("steps = %v", body["steps"])
	}
	code, _ = doJSON(t, "GET", srv.URL+"/api/projects/nope/plan/upgrade", "")
	if code != 404 {
		t.Fatalf("other project = %d", code)
	}
}

func TestM53DraftUpgradeNeedsAUserActor(t *testing.T) {
	e := newEnv(t)
	f := &fakeUpgradePlan{fakePlan: fakePlan{status: loop.Status{Project: e.project, Env: "draft"}}}
	srv := e.upgradeServer(f)
	url := srv.URL + "/api/projects/" + e.project + "/plan/upgrade"
	for name, body := range map[string]string{
		"llm":        `{"actor":{"type":"llm"}}`,
		"agent":      `{"actor":{"type":"agent","session":"s"}}`,
		"no session": `{"actor":{"type":"user"}}`,
		"no actor":   `{}`,
		"not json":   `x`,
	} {
		if code, out := doJSON(t, "POST", url, body); code < 400 || code >= 500 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if f.upgrades != 0 {
		t.Fatalf("upgraded %d time(s) without a user", f.upgrades)
	}
	code, out := doJSON(t, "POST", url, `{"actor":{"type":"user","session":"s1"}}`)
	if code != 200 || f.upgrades != 1 {
		t.Fatalf("user upgrade = %d %v (%d)", code, out, f.upgrades)
	}
	f.upErr = loop.ErrNoUpgrade
	if code, out = doJSON(t, "POST", url, `{"actor":{"type":"user","session":"s1"}}`); code != 409 || out["code"] != "no_upgrade" {
		t.Fatalf("nothing to upgrade = %d %v", code, out)
	}
	f.upErr = errors.New("disk full")
	if code, _ = doJSON(t, "POST", url, `{"actor":{"type":"user","session":"s1"}}`); code != 500 {
		t.Fatalf("failed upgrade = %d", code)
	}
}

// A plan source without stack pinning has no upgrade routes.
func TestM53NoUpgradeRoutesWithoutSupport(t *testing.T) {
	e := newEnv(t)
	srv := e.planServer(&fakePlan{status: loop.Status{Project: e.project}})
	if code, _ := doJSON(t, "GET", srv.URL+"/api/projects/"+e.project+"/plan/upgrade", ""); code != 404 {
		t.Fatalf("code = %d", code)
	}
}

type fakeUpgradePromote struct {
	promoteBase
	mu   sync.Mutex
	plan promote.Plan
	ok   bool
}

func (f *fakeUpgradePromote) PlanUpgrade(context.Context) (promote.Plan, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.plan, f.ok, nil
}

func (f *fakeUpgradePromote) Confirm(context.Context, string, bool) (promote.Gen, error) {
	return promote.Gen{}, promote.ErrStale
}

func TestM53StaleUpgradeReturnsUpgradePlan(t *testing.T) {
	e := newEnv(t)
	f := &fakeUpgradePromote{ok: true, plan: promote.Plan{ID: "upgrade:new", StackVersion: "new", StackFrom: "old"}}
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Promote: f}))
	t.Cleanup(srv.Close)
	url := srv.URL + "/api/projects/" + e.project + "/promote/confirm"
	confirm := func(id string) map[string]any {
		code, body := doJSON(t, "POST", url, `{"planId":"`+id+`","actor":{"type":"user","session":"s1"}}`)
		if code != 409 || body["code"] != "stale_plan" {
			t.Fatalf("confirm = %d %v", code, body)
		}
		plan, _ := body["plan"].(map[string]any)
		return plan
	}
	if p := confirm("upgrade:old"); p["id"] != "upgrade:new" || p["stackFrom"] != "old" {
		t.Errorf("replacement upgrade = %v", p)
	}
	if p := confirm("old"); p["id"] != "plain" {
		t.Errorf("replacement publish = %v", p)
	}
	f.mu.Lock()
	f.ok = false
	f.mu.Unlock()
	if p := confirm("upgrade:old"); p != nil {
		t.Errorf("unexpected replacement after upgrade disappeared: %v", p)
	}
}

func TestM53PromotePlanUpgradeOption(t *testing.T) {
	e := newEnv(t)
	f := &fakeUpgradePromote{ok: true, plan: promote.Plan{ID: "up1", StackVersion: "new", StackFrom: "old", Env: "prod"}}
	f.plan.Steps = []promote.Step{}
	srv := httptest.NewServer(New(Config{Version: "test", Model: e.store, Live: e.live, DefaultProject: e.project, Promote: f}))
	t.Cleanup(srv.Close)
	url := srv.URL + "/api/projects/" + e.project + "/promote/plan"
	code, body := doJSON(t, "POST", url, `{"upgrade":true}`)
	if code != 200 || body["id"] != "up1" || body["stackFrom"] != "old" {
		t.Fatalf("upgrade plan = %d %v", code, body)
	}
	code, body = doJSON(t, "POST", url, `{}`)
	if code != 200 || body["id"] == "up1" {
		t.Fatalf("plain plan = %d %v", code, body)
	}
	f.ok = false
	if code, body = doJSON(t, "POST", url, `{"upgrade":true}`); code != 409 || body["code"] != "no_upgrade" {
		t.Fatalf("no upgrade = %d %v", code, body)
	}
}

// promoteBase answers the parts of PromoteSource the upgrade tests do not use.
type promoteBase struct{}

func (promoteBase) Status(context.Context) (promote.Status, error) { return promote.Status{}, nil }
func (promoteBase) Plan(context.Context) (promote.Plan, error) {
	return promote.Plan{ID: "plain", Env: "prod", Steps: []promote.Step{}}, nil
}
func (promoteBase) Confirm(context.Context, string, bool) (promote.Gen, error) {
	return promote.Gen{}, nil
}
func (promoteBase) PlanRollback(context.Context, int64) (promote.Plan, error) {
	return promote.Plan{}, promote.ErrNoGeneration
}
func (promoteBase) ConfirmRollback(context.Context, int64, string, bool) (promote.Gen, error) {
	return promote.Gen{}, promote.ErrNoGeneration
}
