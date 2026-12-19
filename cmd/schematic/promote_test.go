package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
	"github.com/lawzava/schematic/runtime/integration"
)

// prodShop is the system most promote tests start from: a data block with the
// orders table, a frontend connected to it, and the draft applied.
type prodShop struct {
	*draftEnv
	data, web string
}

func newProdShop(t *testing.T) *prodShop {
	t.Helper()
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	s := &prodShop{draftEnv: e, data: res.IDs[0], web: res.IDs[1]}
	e.apply(model.EdgeConnect{From: s.web, FromPort: "data-api", To: s.data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	s.draftApplied()
	return s
}

// draftApplied waits until the draft applied the model's head.
func (e *draftEnv) draftApplied() {
	e.t.Helper()
	e.waitFor("the draft to apply the head", 10*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == e.head()
	})
}

func (e *draftEnv) apiURL(rest string) string {
	return e.ui.URL + "/api/projects/" + e.app.project + rest
}

// send posts JSON to the UI listener and decodes the JSON answer.
func (e *draftEnv) send(method, url string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *draftEnv) promotePlan() map[string]any {
	e.t.Helper()
	code, plan := e.send("POST", e.apiURL("/promote/plan"), nil)
	if code != 200 {
		e.t.Fatalf("promote plan = %d %v", code, plan)
	}
	return plan
}

func (e *draftEnv) promoteConfirm(plan map[string]any, destructive bool) (int, map[string]any) {
	e.t.Helper()
	return e.send("POST", e.apiURL("/promote/confirm"), map[string]any{
		"planId": plan["id"], "confirmDestructive": destructive, "actor": testUser,
	})
}

// promote plans and confirms in one go and requires the generation to apply.
func (e *draftEnv) promote() map[string]any {
	e.t.Helper()
	plan := e.promotePlan()
	code, out := e.promoteConfirm(plan, false)
	if code != 200 {
		e.t.Fatalf("promote confirm = %d %v", code, out)
	}
	return out
}

func (e *draftEnv) promoteStatus() map[string]any {
	e.t.Helper()
	code, st := e.send("GET", e.apiURL("/promote"), nil)
	if code != 200 {
		e.t.Fatalf("promote status = %d %v", code, st)
	}
	return st
}

func stepTexts(plan map[string]any) []string {
	var out []string
	steps, _ := plan["steps"].([]any)
	for _, s := range steps {
		m := s.(map[string]any)
		out = append(out, m["safety"].(string)+": "+m["description"].(string))
	}
	return out
}

func (e *draftEnv) prodDB() *sql.DB {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.dir, appDataDir, "prod.sqlite")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { db.Close() })
	return db
}

func (e *draftEnv) prodColumns(table string) []string {
	rows, err := e.prodDB().Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

func count(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// M5.1: the first promote creates prod generation 1 and serves the system
// under /prod/ while the draft keeps working; the two have separate data files
// (M2).
func TestM51FirstPromoteServesProdAndDraftKeepsWorking(t *testing.T) {
	s := newProdShop(t)
	if code, _, _ := s.get(s.apps + "/prod/web/"); code != 404 {
		t.Fatalf("prod before the first promote = %d, want 404", code)
	}
	if st := s.promoteStatus(); st["differs"] != true || st["current"] != nil {
		t.Fatalf("status before = %v", st)
	}
	if _, err := s.draftDB().Exec(`INSERT INTO orders (amount) VALUES (7)`); err != nil {
		t.Fatal(err)
	}

	plan := s.promotePlan()
	steps := strings.Join(stepTexts(plan), "\n")
	if plan["id"] == "" || plan["destructive"] != false || plan["generation"] != float64(1) ||
		!strings.Contains(steps, "safe: Create table orders") || !strings.Contains(steps, "frontend web") {
		t.Fatalf("plan = %v", plan)
	}
	// Planning applied nothing.
	if code, _, _ := s.get(s.apps + "/prod/web/"); code != 404 {
		t.Fatalf("planning changed prod: %d", code)
	}
	code, out := s.promoteConfirm(plan, false)
	gen, _ := out["generation"].(map[string]any)
	if code != 200 || gen["status"] != "applied" || gen["seq"] != float64(1) {
		t.Fatalf("confirm = %d %v", code, out)
	}

	// Prod serves the system under /prod/; the Data API is prod's own.
	if code, body, _ := s.get(s.apps + "/prod/web/"); code != 200 || !strings.Contains(body, "<h1>shop</h1>") {
		t.Fatalf("prod site = %d %q", code, body)
	}
	if code, body, _ := s.get(s.apps + "/prod/web/config.json"); code != 200 || !strings.Contains(body, `"dataApiBase":"/prod/web/data"`) {
		t.Fatalf("prod config.json = %d %q", code, body)
	}
	code, body, _ := s.get(s.apps + "/prod/web/data/tables/orders")
	if code != 200 || strings.Contains(body, `"amount":7`) {
		t.Fatalf("prod Data API = %d %q (the draft row must not be there)", code, body)
	}
	// The draft keeps working, with its own row and its own routes.
	code, body, _ = s.get(s.apps + "/draft/web/data/tables/orders")
	if code != 200 || !strings.Contains(body, `"amount":7`) {
		t.Fatalf("draft Data API = %d %q", code, body)
	}
	if code, _, _ := s.get(s.apps + "/draft/web/"); code != 200 {
		t.Fatalf("draft site = %d", code)
	}
	// M2: two files, and prod holds no draft rows.
	if n := count(t, s.prodDB(), "orders"); n != 0 {
		t.Fatalf("prod orders has %d rows", n)
	}
	if n := count(t, s.draftDB(), "orders"); n != 1 {
		t.Fatalf("draft orders has %d rows", n)
	}
	// The pointer and the list.
	st := s.promoteStatus()
	cur, _ := st["current"].(map[string]any)
	if st["differs"] != false || cur["seq"] != float64(1) || st["state"] != "applied" {
		t.Fatalf("status after = %v", st)
	}
	hash, err := s.app.store.SemanticHash(context.Background(), s.app.project)
	if err != nil || cur["semanticHash"] != hash {
		t.Fatalf("generation hash %v, head hash %s (%v)", cur["semanticHash"], hash, err)
	}
	code, list := s.send("GET", s.apiURL("/generations?env=prod"), nil)
	gens, _ := list["generations"].([]any)
	if code != 200 || len(gens) != 1 {
		t.Fatalf("generations = %d %v", code, list)
	}
	g0 := gens[0].(map[string]any)
	if g0["stackVersion"] == "" || g0["plan"] == "" || g0["model"] != nil {
		t.Fatalf("generation = %v", g0)
	}
}

// M5.1: a second promote with a column added applies safely.
func TestM51SecondPromoteWithAColumnAppliesSafely(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (5)`); err != nil {
		t.Fatal(err)
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true},{"id":"c-note","name":"note","type":"text","nullable":true}]}`)})
	s.draftApplied()
	if st := s.promoteStatus(); st["differs"] != true {
		t.Fatalf("status = %v", st)
	}
	plan := s.promotePlan()
	steps := strings.Join(stepTexts(plan), "\n")
	if plan["destructive"] != false || !strings.Contains(steps, "safe: Add column note to table orders") || plan["from"] != float64(1) || plan["generation"] != float64(2) {
		t.Fatalf("plan = %v", plan)
	}
	code, out := s.promoteConfirm(plan, false)
	if gen, _ := out["generation"].(map[string]any); code != 200 || gen["seq"] != float64(2) || gen["status"] != "applied" {
		t.Fatalf("confirm = %d %v", code, out)
	}
	if cols := s.prodColumns("orders"); len(cols) != 2 {
		t.Fatalf("prod columns = %v, want the new one", cols)
	}
	if n := count(t, s.prodDB(), "orders"); n != 1 {
		t.Fatalf("prod rows = %d, want the one row kept", n)
	}
	if code, body, _ := s.get(s.apps + "/prod/web/data/tables/orders"); code != 200 || !strings.Contains(body, `"amount":5`) {
		t.Fatalf("prod Data API = %d %q", code, body)
	}
}

// M10 in prod: removing a table that holds rows is destructive and needs the
// explicit confirm on top of the plan ID.
func TestM10ProdRemoveTableNeedsTheDestructiveConfirm(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	for i := 1; i <= 3; i++ {
		if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig()})
	plan := s.promotePlan()
	steps := strings.Join(stepTexts(plan), "\n")
	if plan["destructive"] != true || !strings.Contains(steps, "destructive: Drop table orders (3 rows)") {
		t.Fatalf("plan = %v", plan)
	}
	// The reason is part of the plan.
	for _, st := range plan["steps"].([]any) {
		if m := st.(map[string]any); m["safety"] == "destructive" && !strings.Contains(m["reason"].(string), "cannot be undone") {
			t.Fatalf("destructive step reason = %v", m["reason"])
		}
	}
	code, out := s.promoteConfirm(plan, false)
	if code != 400 || out["code"] != "destructive_unconfirmed" {
		t.Fatalf("confirm without consent = %d %v", code, out)
	}
	if n := count(t, s.prodDB(), "orders"); n != 3 {
		t.Fatalf("the table lost rows without consent: %d", n)
	}
	if code, list := s.send("GET", s.apiURL("/generations"), nil); code != 200 || len(list["generations"].([]any)) != 1 {
		t.Fatalf("a refused confirm recorded a generation: %v", list)
	}
	code, out = s.promoteConfirm(plan, true)
	if gen, _ := out["generation"].(map[string]any); code != 200 || gen["status"] != "applied" || gen["seq"] != float64(2) {
		t.Fatalf("confirm with consent = %d %v", code, out)
	}
	if cols := s.prodColumns("orders"); len(cols) != 0 {
		t.Fatalf("the table is still there: %v", cols)
	}
}

// A stale plan id is rejected with the current plan, and nothing is applied.
func TestM51StalePlanIDIsRejected(t *testing.T) {
	s := newProdShop(t)
	plan := s.promotePlan()
	s.apply(model.NodeAdd{Kind: "data", Slug: "crm", Config: tablesConfig(`{"id":"t-people","name":"people","columns":[{"id":"c-n","name":"name","type":"text","nullable":true}]}`)})
	s.draftApplied()
	code, out := s.promoteConfirm(plan, false)
	if code != 409 || out["code"] != "stale_plan" {
		t.Fatalf("confirm of a stale plan = %d %v", code, out)
	}
	fresh, _ := out["plan"].(map[string]any)
	if fresh == nil || fresh["id"] == plan["id"] {
		t.Fatalf("the rejection should carry the new plan: %v", out)
	}
	if code, _, _ := s.get(s.apps + "/prod/web/"); code != 404 {
		t.Fatalf("a stale confirm changed prod: %d", code)
	}
	if code, out := s.send("POST", s.apiURL("/promote/confirm"), map[string]any{"planId": "0123456789abcdef", "actor": testUser}); code != 409 {
		t.Fatalf("confirm of an unknown id = %d %v", code, out)
	}
	// Only a user may promote.
	if code, out := s.send("POST", s.apiURL("/promote/confirm"), map[string]any{"planId": fresh["id"], "actor": map[string]any{"type": "agent", "session": "s1"}}); code != 403 {
		t.Fatalf("an agent promoted: %d %v", code, out)
	}
}

// A failed apply leaves the prod pointer on the previous generation, prod keeps
// serving it, and the status says what applied.
func TestM51FailedApplyKeepsThePreviousGeneration(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer","nullable":true},{"id":"c-note","name":"note","type":"text","nullable":true}]}`)})
	s.draftApplied()

	d := s.app.draft
	d.mu.Lock()
	realLoad := d.load
	d.load = func([]byte) error { return errors.New("caddy: reload failed") }
	d.mu.Unlock()

	plan := s.promotePlan()
	code, out := s.promoteConfirm(plan, false)
	gen, _ := out["generation"].(map[string]any)
	if code != 500 || out["code"] != "apply_failed" || gen["status"] != "failed" || gen["seq"] != float64(2) {
		t.Fatalf("confirm = %d %v", code, out)
	}
	if res, _ := gen["result"].(string); !strings.Contains(res, "reload failed") || !strings.Contains(res, "sqlite.table") || !strings.Contains(res, "previous generation") {
		t.Fatalf("the result should say what applied and what failed: %q", gen["result"])
	}
	st := s.promoteStatus()
	cur, _ := st["current"].(map[string]any)
	if cur["seq"] != float64(1) || st["state"] != "failed" || st["differs"] != true {
		t.Fatalf("status = %v", st)
	}
	if code, _, _ := s.get(s.apps + "/prod/web/"); code != 200 {
		t.Fatalf("prod stopped serving its previous generation: %d", code)
	}
	list := func() []any {
		_, l := s.send("GET", s.apiURL("/generations"), nil)
		return l["generations"].([]any)
	}
	if g := list(); len(g) != 2 || g[0].(map[string]any)["status"] != "failed" || g[1].(map[string]any)["status"] != "applied" {
		t.Fatalf("generations = %v", g)
	}

	// The cause goes away; the next promote starts from what prod holds.
	d.mu.Lock()
	d.load = realLoad
	d.mu.Unlock()
	plan = s.promotePlan()
	code, out = s.promoteConfirm(plan, false)
	if gen, _ := out["generation"].(map[string]any); code != 200 || gen["seq"] != float64(3) || gen["status"] != "applied" {
		t.Fatalf("retry = %d %v", code, out)
	}
	if cur, _ := s.promoteStatus()["current"].(map[string]any); cur["seq"] != float64(3) {
		t.Fatalf("pointer = %v", cur)
	}
}

// The prod Data API works with prod auth: its own users, its own sessions.
func TestM51ProdDataAPIWorksWithProdAuth(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>notes</h1>")
	res := e.apply(
		model.NodeAdd{ID: "01J00000000000000000000001", Kind: "users", Slug: "users", Config: json.RawMessage(`{"roles":[{"id":"r-admin","name":"admin"}]}`)},
		model.NodeAdd{ID: "01J00000000000000000000002", Kind: "data", Slug: "shop", Config: tablesConfig(notesTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
		// A users ref needs its identity edge by the end of the change (issue 96).
		model.EdgeConnect{From: "01J00000000000000000000002", FromPort: "identity", To: "01J00000000000000000000001", ToPort: "identity", Config: json.RawMessage(`{}`)},
	)
	users, data, web := res.IDs[0], res.IDs[1], res.IDs[2]
	e.apply(
		model.EdgeConnect{From: web, FromPort: "identity", To: users, ToPort: "identity", Config: json.RawMessage(`{}`)},
		model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)},
	)
	e.draftApplied()
	plan := e.promotePlan()
	steps := strings.Join(stepTexts(plan), "\n")
	for _, want := range []string{"Add users block (email and password sign-in)", "sign-in for frontend web", "access of web to data shop"} {
		if !strings.Contains(steps, want) {
			t.Errorf("plan lacks %q:\n%s", want, steps)
		}
	}
	if code, out := e.promoteConfirm(plan, false); code != 200 {
		t.Fatalf("promote = %d %v", code, out)
	}

	authURL, notes := e.apps+"/prod/web/auth", e.apps+"/prod/web/data/tables/notes"
	draftAuth := e.apps + "/draft/web/auth"
	ada := newBrowser(t)
	if code, body, _ := ada.do("GET", notes, ""); code != 401 {
		t.Fatalf("prod Data API without a session = %d %s, want 401", code, body)
	}
	if code, body, _ := ada.do("POST", authURL+"/signup", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`); code != 201 {
		t.Fatalf("prod sign-up = %d %s", code, body)
	}
	if code, body, _ := ada.do("POST", notes, `{"body":"first"}`); code != 201 {
		t.Fatalf("prod create = %d %s", code, body)
	}
	if code, body, _ := ada.do("GET", notes, ""); code != 200 || !strings.Contains(body, "first") {
		t.Fatalf("prod list = %d %s", code, body)
	}
	// Prod users are not draft users, and a prod session is no draft session.
	if code, _, _ := newBrowser(t).do("POST", draftAuth+"/signin", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`); code != 401 {
		t.Fatalf("a prod user signed in to the draft: %d", code)
	}
	if code, _, _ := ada.do("GET", e.apps+"/draft/web/data/tables/notes", ""); code != 401 {
		t.Fatalf("a prod session opened the draft Data API: %d", code)
	}
	for _, env := range []string{"draft", "prod"} {
		if matches, _ := filepath.Glob(filepath.Join(e.dir, authDir, env, "*.sqlite")); len(matches) != 1 {
			t.Errorf("users databases of %s = %v", env, matches)
		}
	}
}

// Prod egress goes through the same single path: private addresses are
// refused and the capture inbox is never written; only metadata is kept.
func TestM51ProdEgressRefusesPrivateAddressesAndNeverCaptures(t *testing.T) {
	e := newDraftEnv(t)
	d := e.app.draft
	before := len(captureItems(t, d))
	ctx := context.Background()
	for _, target := range []string{"http://127.0.0.1:9/x", "http://10.0.0.7/x", "http://[fd00::1]/x"} {
		_, err := d.egress.Do(ctx, "prod", egress.Request{Method: "GET", URL: target, Source: "logic:a/b"})
		if err == nil || !strings.Contains(err.Error(), "not public") {
			t.Errorf("%s: err = %v, want a refusal for a non-public address", target, err)
		}
	}
	if _, err := d.egress.Send(ctx, "prod", egress.Message{From: "a@example.test", To: []string{"b@example.test"}, Subject: "s"}); !errors.Is(err, egress.ErrNoMailTransport) {
		t.Errorf("prod email without a transport = %v", err)
	}
	if after := len(captureItems(t, d)); after != before {
		t.Fatalf("prod wrote to the capture inbox: %d items before, %d after", before, after)
	}
	calls := d.ledger.List()
	if len(calls) != 4 {
		t.Fatalf("ledger = %+v", calls)
	}
	for _, c := range calls {
		if c.Outcome != "failed" || c.At.IsZero() || c.Source == "" && c.Kind == "request" {
			t.Errorf("ledger entry = %+v", c)
		}
	}
	code, out := e.send("GET", e.apiURL("/environments/prod/egress"), nil)
	if code != 200 || len(out["calls"].([]any)) != 4 {
		t.Fatalf("egress log = %d %v", code, out)
	}
	if code, _ := e.send("GET", e.apiURL("/environments/prod/captures"), nil); code != 404 {
		t.Fatalf("prod has a capture inbox endpoint: %d", code)
	}
}

type spyCreds struct {
	inner integration.Credentials
	asked []string
}

func (s *spyCreds) Lookup(ctx context.Context, env, name string) (string, bool, error) {
	s.asked = append(s.asked, env+"/"+name)
	return s.inner.Lookup(ctx, env, name)
}

// A prod integration with a missing prod secret fails and never reads the draft
// secret of the same name.
func TestM51ProdIntegrationWithMissingSecretFailsAndNeverReadsDraft(t *testing.T) {
	e := newDraftEnv(t)
	ctx := context.Background()
	draftKey := "key-" + "draft-0123456789"
	if err := e.app.store.SetEnvSecret(ctx, e.app.project, "draft", "MAIL_KEY", draftKey); err != nil {
		t.Fatal(err)
	}
	spy := &spyCreds{inner: envCredentials{store: e.app.store, project: e.app.project}}
	run := &integration.Runner{Out: e.app.draft.egress, Creds: spy, Env: "prod"}
	preset := integration.Preset{ID: "mail", Slug: "mail", Kind: integration.Email, From: "App <app@example.test>", Credentials: map[string]string{"apiKey": "MAIL_KEY"}}
	before := len(captureItems(t, e.app.draft))
	_, err := run.Do(ctx, preset, "send", []byte(`{"to":"ann@example.test","subject":"s","text":"t"}`), "logic:a/mail")
	if err == nil || !strings.Contains(err.Error(), "MAIL_KEY") || !strings.Contains(err.Error(), "prod") {
		t.Fatalf("prod send without its secret = %v", err)
	}
	if strings.Contains(err.Error(), draftKey) {
		t.Fatal("the error carries a secret")
	}
	if len(spy.asked) == 0 {
		t.Fatal("the credential was never looked up")
	}
	for _, a := range spy.asked {
		if a != "prod/MAIL_KEY" {
			t.Fatalf("looked up %q; prod may only read the prod environment", a)
		}
	}
	if after := len(captureItems(t, e.app.draft)); after != before {
		t.Fatalf("a stub was captured: %d -> %d", before, after)
	}
	if calls := e.app.draft.ledger.List(); len(calls) != 0 {
		t.Fatalf("something was sent: %+v", calls)
	}
}

// M12: a secret value never reaches a generation; the model names it.
func TestM12SecretStaysOutOfTheGeneration(t *testing.T) {
	e := newDraftEnv(t)
	ctx := context.Background()
	secret := "key-" + "prod-0123456789ab"
	if err := e.app.store.SetEnvSecret(ctx, e.app.project, "prod", "MAIL_KEY", secret); err != nil {
		t.Fatal(err)
	}
	e.apply(model.NodeAdd{Kind: "integration", Slug: "mail", Config: json.RawMessage(`{"preset":"email","from":"App <app@example.test>","credentials":{"apiKey":"MAIL_KEY"}}`)})
	e.draftApplied()
	e.promote()
	g, err := e.app.store.GetGeneration(ctx, e.app.project, "prod", 1)
	if err != nil {
		t.Fatal(err)
	}
	if all := string(g.Model) + g.Plan + g.Result; strings.Contains(all, secret) || !strings.Contains(string(g.Model), "MAIL_KEY") {
		t.Fatalf("generation = %s / %s / %s", g.Model, g.Plan, g.Result)
	}
}

func checkReady(t *testing.T, a *app, want int) {
	t.Helper()
	w := httptest.NewRecorder()
	a.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
	if w.Code != want || strings.Contains(w.Body.String(), "private detail") {
		t.Fatalf("ready = %d %q, want %d without restore details", w.Code, w.Body, want)
	}
}

func TestReadyWithoutProdGeneration(t *testing.T) {
	e := newDraftEnv(t)
	select {
	case <-e.app.prod.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("prod restore did not finish")
	}
	checkReady(t, e.app, http.StatusOK)
}

func TestReadinessPendingFailedAndRecoveredByPromotion(t *testing.T) {
	s := newProdShop(t)
	p := s.app.prod
	<-p.ready // replace the empty startup restore with a controlled failure
	fail := make(chan struct{})
	p.startRestore(func(ctx context.Context) error {
		select {
		case <-fail:
			return errors.New("private detail")
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	checkReady(t, s.app, http.StatusServiceUnavailable)
	close(fail)
	<-p.ready
	checkReady(t, s.app, http.StatusServiceUnavailable)
	w := httptest.NewRecorder()
	s.app.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"status":"ok","version":"test"}` {
		t.Fatalf("health = %d %q", w.Code, w.Body)
	}
	s.promote()
	checkReady(t, s.app, http.StatusOK)
}

func TestStopRestoreCancelsAndJoins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &prod{}
		cancelled, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
		p.startRestore(func(ctx context.Context) error {
			<-ctx.Done()
			close(cancelled)
			<-release
			return ctx.Err()
		})
		go func() {
			p.stopRestore()
			close(stopped)
		}()
		synctest.Wait()
		select {
		case <-cancelled:
		default:
			t.Fatal("shutdown did not cancel restore")
		}
		select {
		case <-stopped:
			t.Fatal("shutdown returned while restore still used resources")
		default:
		}
		close(release)
		<-stopped
	})
}

// After a restart prod serves its current generation again, from the stored
// model, without a new generation.
func TestM51RestartRestoresTheCurrentGeneration(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	dir := s.dir
	s.ui.Close()
	s.app.close()

	addr := freePort(t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	b, err := newApp(context.Background(), config{DataDir: dir, AppsAddr: addr, GoCache: sharedGoCache()}, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	select {
	case <-b.prod.ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the prod restore never finished")
	}
	if b.prod.restoreErr != nil {
		t.Fatal(b.prod.restoreErr)
	}
	checkReady(t, b, http.StatusOK)
	e := &draftEnv{t: t, app: b, dir: dir, apps: "http://" + addr}
	e.waitFor("the draft to apply", 10*time.Second, func() bool { return b.draft.loop.Status().State == "applied" })
	if code, body, _ := e.get(e.apps + "/prod/web/"); code != 200 || !strings.Contains(body, "<h1>shop</h1>") {
		t.Fatalf("prod after a restart = %d %q", code, body)
	}
	if code, _, _ := e.get(e.apps + "/draft/web/"); code != 200 {
		t.Fatalf("draft after a restart = %d", code)
	}
	gens, err := b.store.ListGenerations(context.Background(), b.project, "prod", 10)
	if err != nil || len(gens) != 1 {
		t.Fatalf("generations = %+v %v", gens, err)
	}
}

// A failed promote that already changed prod's SQLite leaves prod unable to go
// back to the previous generation without a destructive step. A restart must
// still serve that generation's routes, never apply the destructive step by
// itself, and say in the status that prod is degraded and why.
func TestM51RestartAfterAFailedPromoteServesThePreviousGenerationDegraded(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	for i := 1; i <= 3; i++ {
		if _, err := s.prodDB().Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	s.apply(model.NodeConfigure{ID: s.data, Patch: tablesConfig(
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"text","nullable":true}]}`)})
	d := s.app.draft
	d.mu.Lock()
	d.load = func([]byte) error { return errors.New("caddy: reload failed") }
	d.mu.Unlock()
	plan := s.promotePlan()
	if plan["destructive"] != true {
		t.Fatalf("a populated column type change should be destructive: %v", plan)
	}
	code, out := s.promoteConfirm(plan, true)
	if code != 500 || out["code"] != "apply_failed" {
		t.Fatalf("confirm = %d %v", code, out)
	}
	var typ string
	if err := s.prodDB().QueryRow(`SELECT type FROM pragma_table_info('orders') WHERE name='amount'`).Scan(&typ); err != nil || !strings.EqualFold(typ, "text") {
		t.Fatalf("prod column type = %q %v: SQLite should already have changed", typ, err)
	}
	dir := s.dir
	s.ui.Close()
	s.app.close()

	addr := freePort(t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
	b, err := newApp(context.Background(), config{DataDir: dir, AppsAddr: addr, GoCache: sharedGoCache()}, "test", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	select {
	case <-b.prod.ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the prod restore never finished")
	}
	if b.prod.restoreErr != nil {
		t.Fatalf("restore = %v", b.prod.restoreErr)
	}
	e := &draftEnv{t: t, app: b, dir: dir, apps: "http://" + addr}
	e.ui = httptest.NewServer(b.handler)
	defer e.ui.Close()
	if code, body, _ := e.get(e.apps + "/prod/web/"); code != 200 || !strings.Contains(body, "<h1>shop</h1>") {
		t.Fatalf("prod after the restart = %d %q; it must serve the previous generation", code, body)
	}
	// The destructive reverse migration was not applied.
	if n := count(t, e.prodDB(), "orders"); n != 3 {
		t.Fatalf("prod rows = %d", n)
	}
	st := e.promoteStatus()
	cur, _ := st["current"].(map[string]any)
	pending, _ := st["pending"].([]any)
	if st["state"] != "degraded" || cur["seq"] != float64(1) || len(pending) == 0 {
		t.Fatalf("status = %v", st)
	}
	step := pending[0].(map[string]any)
	if !strings.Contains(step["description"].(string), "orders") || step["reason"] == "" || step["safety"] != "destructive" {
		t.Fatalf("pending step = %v", step)
	}
}

const (
	custTable = `{"id":"t-cust","name":"customers","columns":[{"id":"c-name","name":"name","type":"text","nullable":true}]}`
	// ordersText is the orders table with its amount converted to text.
	ordersText = `{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"text","nullable":true}]}`
)

// degradedShop builds generation 1 with populated customers and orders, makes a
// promote fail after SQLite changed (customers dropped, orders.amount
// converted), restarts the app and returns it. Restoring generation 1 now needs
// a safe step (recreate customers) and a destructive one (reverse the
// conversion).
func degradedShop(t *testing.T) *draftEnv {
	t.Helper()
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable, custTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	data, web := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	e.draftApplied()
	e.promote()
	for i := 1; i <= 3; i++ {
		if _, err := e.prodDB().Exec(`INSERT INTO orders (amount) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"ann", "bob"} {
		if _, err := e.prodDB().Exec(`INSERT INTO customers (name) VALUES (?)`, n); err != nil {
			t.Fatal(err)
		}
	}
	e.apply(model.NodeConfigure{ID: data, Patch: tablesConfig(ordersText)})
	d := e.app.draft
	d.mu.Lock()
	d.load = func([]byte) error { return errors.New("caddy: reload failed") }
	d.mu.Unlock()
	plan := e.promotePlan()
	if code, out := e.promoteConfirm(plan, true); code != 500 {
		t.Fatalf("confirm = %d %v", code, out)
	}
	if len(e.prodColumns("customers")) != 0 {
		t.Fatal("the failed promote should already have dropped customers")
	}
	dir := e.dir
	e.ui.Close()
	e.app.close()

	addr := freePort(t)
	opts := defaultRunOptions()
	withDraftDebounce(30 * time.Millisecond)(&opts)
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
		t.Fatalf("restore = %v", b.prod.restoreErr)
	}
	r := &draftEnv{t: t, app: b, dir: dir, apps: "http://" + addr, nextID: 100}
	r.ui = httptest.NewServer(b.handler)
	t.Cleanup(r.ui.Close)
	return r
}

// A restart applies every safe step of an adapter and skips only the
// destructive ones: customers is recreated and served, orders.amount stays
// converted and is listed as pending.
func TestM51RestoreAppliesSafeStepsAndSkipsOnlyTheDestructiveOnes(t *testing.T) {
	e := degradedShop(t)
	if cols := e.prodColumns("customers"); len(cols) != 1 {
		t.Fatalf("customers after the restart = %v; the safe step must have been applied", cols)
	}
	if code, body, _ := e.get(e.apps + "/prod/web/data/tables/customers"); code != 200 {
		t.Fatalf("prod Data API for customers = %d %q", code, body)
	}
	var typ string
	if err := e.prodDB().QueryRow(`SELECT type FROM pragma_table_info('orders') WHERE name='amount'`).Scan(&typ); err != nil || !strings.EqualFold(typ, "text") {
		t.Fatalf("orders.amount = %q %v; the destructive reverse conversion must not run", typ, err)
	}
	if n := count(t, e.prodDB(), "orders"); n != 3 {
		t.Fatalf("orders rows = %d", n)
	}
	st := e.promoteStatus()
	pending, _ := st["pending"].([]any)
	if st["state"] != "degraded" || len(pending) != 1 {
		t.Fatalf("status = %v", st)
	}
	step := pending[0].(map[string]any)
	if desc := step["description"].(string); !strings.Contains(desc, "orders") || strings.Contains(desc, "customers") || step["safety"] != "destructive" {
		t.Fatalf("pending = %v", step)
	}
	if !strings.Contains(step["reason"].(string), "still") {
		t.Fatalf("the pending step should say what still depends on it: %v", step["reason"])
	}
}

// A degraded prod whose generation equals the draft head is repaired by a
// promote: the plan lists the pending step (destructive, gated), and once
// confirmed prod is applied again.
func TestM51DegradedProdWithAnEqualDraftIsRepairedByAPromote(t *testing.T) {
	e := degradedShop(t)
	_, snap := e.send("GET", e.apiURL("/snapshot"), nil)
	var data string
	for _, n := range snap["nodes"].([]any) {
		if m := n.(map[string]any); m["kind"] == "data" {
			data = m["id"].(string)
		}
	}
	e.apply(model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, custTable)})
	st := e.promoteStatus()
	if st["state"] != "degraded" || st["differs"] != false {
		t.Fatalf("status = %v: the draft should equal generation 1", st)
	}
	plan := e.promotePlan()
	steps := strings.Join(stepTexts(plan), "\n")
	if plan["empty"] == true || plan["destructive"] != true || !strings.Contains(steps, "destructive:") || !strings.Contains(steps, "orders") {
		t.Fatalf("plan = %v", plan)
	}
	if code, out := e.promoteConfirm(plan, false); code != 400 || out["code"] != "destructive_unconfirmed" {
		t.Fatalf("confirm without consent = %d %v", code, out)
	}
	code, out := e.promoteConfirm(plan, true)
	if gen, _ := out["generation"].(map[string]any); code != 200 || gen["status"] != "applied" {
		t.Fatalf("confirm = %d %v", code, out)
	}
	st = e.promoteStatus()
	if st["state"] != "applied" || st["pending"] != nil {
		t.Fatalf("status after the repair = %v", st)
	}
	var typ string
	if err := e.prodDB().QueryRow(`SELECT type FROM pragma_table_info('orders') WHERE name='amount'`).Scan(&typ); err != nil || !strings.EqualFold(typ, "integer") {
		t.Fatalf("orders.amount = %q %v after the repair", typ, err)
	}
	if n := count(t, e.prodDB(), "orders"); n != 3 {
		t.Fatalf("orders rows = %d", n)
	}
}

// A draft publish after a promote keeps the prod routes: the shared Caddy
// configuration always holds both environments.
func TestM51DraftPublishKeepsTheProdRoutes(t *testing.T) {
	s := newProdShop(t)
	s.promote()
	art := s.zipArtifact("<h1>second</h1>")
	s.apply(model.NodeAdd{Kind: "frontend", Slug: "second", Config: frontendConfig(art)})
	s.draftApplied()
	if code, body, _ := s.get(s.apps + "/draft/second/"); code != 200 || !strings.Contains(body, "second") {
		t.Fatalf("new draft frontend = %d %q", code, body)
	}
	if code, body, _ := s.get(s.apps + "/prod/web/"); code != 200 || !strings.Contains(body, "<h1>shop</h1>") {
		t.Fatalf("the draft publish dropped the prod routes: %d %q", code, body)
	}
	if code, _, _ := s.get(s.apps + "/prod/second/"); code != 404 {
		t.Fatalf("a draft-only frontend leaked into prod: %d", code)
	}
}

func captureItems(t *testing.T, d *draft) []any {
	t.Helper()
	p, err := d.captures.List(context.Background(), capture.Query{})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]any, len(p.Items))
	for i, it := range p.Items {
		out[i] = it
	}
	return out
}
