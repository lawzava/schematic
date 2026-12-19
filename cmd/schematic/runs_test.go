package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lawzava/schematic/model"
)

// M4.2 end to end (issue #114): a logic run that fails is visible through the
// API shapes the UI reads. An HTTP trigger sends mail through an integration
// block without a from address: the run fails, the event stream says runs
// finished, runs/latest marks the block failed and the block's runs name the
// failing step. Setting a from address and running again clears it.
func TestM42FailedRunVisibleThroughTheAPI(t *testing.T) {
	e := newDraftEnv(t)
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	mail := e.apply(model.NodeAdd{Kind: "integration", Slug: "night2-mail", Config: json.RawMessage(`{"preset":"email"}`)}).IDs[0]
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	// The edge comes first: a step that calls a block needs it (M6).
	e.apply(model.EdgeConnect{From: api, FromPort: "outbound", To: mail, ToPort: "outbound"})
	hook := node("trigger.http", "go", `{"method":"POST","path":"/go"}`)
	send := node("step.call", "send-report", `{"target":"night2-mail","action":"send","input":{"to":["ann@example.test"],"subject":"Report","text":"Hi"}}`)
	reply := node("step.respond", "reply", `{"body":{"ok":true}}`)
	e.apply(
		model.EdgeConnect{From: send, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: send, ToPort: "out"},
	)
	e.waitApplied()
	events := e.openEvents()

	if code, body := e.post(e.apps+"/draft/report/go", `{}`); code != 500 || !strings.Contains(body, "no from address") {
		t.Fatalf("POST /draft/report/go = %d %s", code, body)
	}
	events.expect(t, "runs", `"blocks":["`+api+`"]`)

	type run struct {
		Block, Status, Error, TriggerKind string
		Steps                             []struct{ Slug, Status, Error string }
	}
	latest := func() map[string]run {
		t.Helper()
		code, body, _ := e.get(e.apiURL("/runs/latest"))
		var out struct{ Runs []run }
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("GET runs/latest = %d %s", code, body)
		}
		m := map[string]run{}
		for _, r := range out.Runs {
			m[r.Block] = r
		}
		return m
	}
	got := latest()[api]
	want := "step send-report: the message has no from address: set one on the night2-mail integration block"
	if got.Status != "error" || got.Error != want || got.TriggerKind != "trigger.http" {
		t.Fatalf("latest run = %+v", got)
	}
	code, body, _ := e.get(e.apiURL("/blocks/" + api + "/runs"))
	var list struct{ Runs []run }
	if code != 200 || json.Unmarshal([]byte(body), &list) != nil || len(list.Runs) != 1 {
		t.Fatalf("GET runs = %d %s", code, body)
	}
	steps := list.Runs[0].Steps
	if len(steps) != 1 || steps[0].Slug != "send-report" || steps[0].Status != "error" {
		t.Fatalf("steps = %+v", steps)
	}

	// The fix: a from address on the integration block. The next run succeeds
	// and replaces the failure.
	e.apply(model.NodeConfigure{ID: mail, Patch: json.RawMessage(`{"from":"Shop <shop@example.test>"}`)})
	e.waitApplied()
	if code, body := e.post(e.apps+"/draft/report/go", `{}`); code != 200 {
		t.Fatalf("POST after the fix = %d %s", code, body)
	}
	if got := latest()[api]; got.Status != "ok" || got.Error != "" {
		t.Fatalf("latest after the fix = %+v", got)
	}
	code, body, _ = e.get(e.apiURL("/blocks/" + api + "/runs"))
	if json.Unmarshal([]byte(body), &list) != nil || len(list.Runs) != 2 || list.Runs[0].Status != "ok" || list.Runs[1].Status != "error" {
		t.Fatalf("runs after the fix = %d %s", code, body)
	}
}

// prodRun is a run record as the runs endpoints answer it.
type prodRun struct {
	ID, Block, Status, Error, TriggerKind string
	Steps                                 []struct{ Slug, Status, Error string }
}

// runList reads a runs endpoint of the UI listener.
func (e *draftEnv) runList(path string) []prodRun {
	e.t.Helper()
	code, body, _ := e.get(e.apiURL(path))
	var out struct{ Runs []prodRun }
	if code != 200 || json.Unmarshal([]byte(body), &out) != nil || out.Runs == nil {
		e.t.Fatalf("GET %s = %d %s", path, code, body)
	}
	return out.Runs
}

// Prod runs (founder request, 2026-11-16) end to end. Before the first
// promote the prod endpoints answer empty lists. A prod HTTP trigger whose run
// fails is told on the event stream as a prod "runs" event, shows through
// /environments/prod/runs/latest and the block's prod runs, and never in the
// draft ones. A fix promoted to prod and a run that succeeds clear it.
func TestM42ProdRunsVisibleThroughTheProdEndpoints(t *testing.T) {
	e := newDraftEnv(t)
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "report"}).IDs[0]
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	hook := node("trigger.http", "go", `{"method":"POST","path":"/go"}`)
	check := node("step.condition", "check", `{"expression":"1 + 1"}`)
	reply := node("step.respond", "reply", `{"body":{"ok":true}}`)
	e.apply(
		model.EdgeConnect{From: check, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: check, ToPort: "true"},
	)
	e.draftApplied()
	for _, path := range []string{"/environments/prod/runs/latest", "/environments/prod/blocks/" + api + "/runs"} {
		if got := e.runList(path); len(got) != 0 {
			t.Fatalf("GET %s before the first promote = %+v", path, got)
		}
	}
	e.promote()
	events := e.openEvents()

	if code, body := e.post(e.apps+"/prod/report/go", `{}`); code != 500 || !strings.Contains(body, "true or false") {
		t.Fatalf("POST /prod/report/go = %d %s", code, body)
	}
	events.expect(t, "runs", `{"blocks":["`+api+`"],"env":"prod"}`)
	latest := e.runList("/environments/prod/runs/latest")
	if len(latest) != 1 || latest[0].Block != api || latest[0].Status != "error" || !strings.HasPrefix(latest[0].Error, "step check: ") || latest[0].TriggerKind != "trigger.http" {
		t.Fatalf("prod latest = %+v", latest)
	}
	runs := e.runList("/environments/prod/blocks/" + api + "/runs")
	if len(runs) != 1 || runs[0].ID != latest[0].ID || len(runs[0].Steps) != 1 || runs[0].Steps[0].Slug != "check" {
		t.Fatalf("prod runs = %+v", runs)
	}
	// The draft never ran: its endpoints, prefixed or not, do not show it.
	for _, path := range []string{"/runs/latest", "/environments/draft/runs/latest", "/blocks/" + api + "/runs", "/environments/draft/blocks/" + api + "/runs"} {
		if got := e.runList(path); len(got) != 0 {
			t.Fatalf("GET %s shows a prod run: %+v", path, got)
		}
	}

	// The fix, promoted: the next prod run succeeds and becomes the latest.
	e.apply(model.NodeConfigure{ID: check, Patch: json.RawMessage(`{"expression":"true"}`)})
	e.draftApplied()
	e.promote()
	if code, body := e.post(e.apps+"/prod/report/go", `{}`); code != 200 {
		t.Fatalf("POST after the fix = %d %s", code, body)
	}
	if latest := e.runList("/environments/prod/runs/latest"); len(latest) != 1 || latest[0].Status != "ok" || latest[0].Error != "" {
		t.Fatalf("prod latest after the fix = %+v", latest)
	}
	if runs := e.runList("/environments/prod/blocks/" + api + "/runs?limit=5"); len(runs) != 2 || runs[0].Status != "ok" || runs[1].Status != "error" {
		t.Fatalf("prod runs after the fix = %+v", runs)
	}
}

// M12 for prod runs, end to end. Prod uses its own credentials and sends for
// real: an email without a mail transport and a bearer request to an address
// that is not public both fail with the prod secret looked up and attached.
// The prod runs API, the event stream and the logs say why each run failed
// and never hold a secret value.
func TestM42ProdRunFailuresAndM12SecretsStayOut(t *testing.T) {
	var web atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { web.Add(1) }))
	defer svc.Close()
	logs := &lockedBuffer{}
	e := newDraftEnvWith(t, nil, func(o *runOptions) {
		o.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	values := e.apiURL("/environments/prod/values")
	for name, value := range map[string]string{"MAIL_KEY": e2eMailKey, "API_TOKEN": e2eAPIToken} {
		if code, text := e.do("PUT", values+"/"+name, `{"actor":{"type":"user","session":"tab-1"},"value":"`+value+`","secret":true}`); code != 200 {
			t.Fatalf("PUT %s = %d %s", name, code, text)
		}
	}
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "night"}).IDs[0]
	mail := e.apply(model.NodeAdd{Kind: "integration", Slug: "mail", Config: json.RawMessage(
		`{"preset":"email","from":"Shop <shop@example.test>","credentials":{"apiKey":"MAIL_KEY"}}`)}).IDs[0]
	hooks := e.apply(model.NodeAdd{Kind: "integration", Slug: "hooks", Config: json.RawMessage(
		`{"preset":"http-api","baseURL":"` + svc.URL + `","auth":"bearer","credentials":{"token":"API_TOKEN"}}`)}).IDs[0]
	e.apply(
		model.EdgeConnect{From: api, FromPort: "outbound", To: mail, ToPort: "outbound"},
		model.EdgeConnect{From: api, FromPort: "outbound", To: hooks, ToPort: "outbound"},
	)
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	mailHook := node("trigger.http", "mail", `{"method":"POST","path":"/mail"}`)
	send := node("step.call", "send", `{"target":"mail","action":"send","input":{"to":["ann@example.test"],"subject":"Report","text":"Hi"}}`)
	webHook := node("trigger.http", "web", `{"method":"POST","path":"/web"}`)
	hit := node("step.call", "hit", `{"target":"hooks","action":"request","input":{"method":"POST","path":"/orders"}}`)
	e.apply(
		model.EdgeConnect{From: send, FromPort: "in", To: mailHook, ToPort: "out"},
		model.EdgeConnect{From: hit, FromPort: "in", To: webHook, ToPort: "out"},
	)
	e.draftApplied()
	e.promote()
	events := e.openEvents()

	var seen []string
	for path, want := range map[string]string{
		"/prod/night/mail": "prod has no mail transport configured",
		"/prod/night/web":  "the host resolves to an address that is not public",
	} {
		code, body := e.post(e.apps+path, `{}`)
		if code != 500 || !strings.Contains(body, want) {
			t.Fatalf("POST %s = %d %s", path, code, body)
		}
		seen = append(seen, body)
	}
	events.expect(t, "runs", `"env":"prod"`)
	if web.Load() != 0 {
		t.Fatal("prod reached a loopback address")
	}
	runs := e.runList("/environments/prod/blocks/" + api + "/runs")
	if len(runs) != 2 || runs[0].Status != "error" || runs[1].Status != "error" {
		t.Fatalf("prod runs = %+v", runs)
	}
	for _, path := range []string{"/environments/prod/blocks/" + api + "/runs", "/environments/prod/runs/latest", "/blocks/" + api + "/runs", "/runs/latest"} {
		_, text, _ := e.get(e.apiURL(path))
		seen = append(seen, text)
	}
	seen = append(seen, logs.String())
	for i, text := range seen {
		for _, s := range []string{e2eMailKey, e2eAPIToken} {
			if strings.Contains(text, s) {
				t.Errorf("a prod secret is in output %d: %.300s", i, text)
			}
		}
	}
}
