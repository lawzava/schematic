package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// Issue #113, end to end: a new table without a column and a new frontend
// without a source are editing states. The complete table applies and is
// served, the draft reads incomplete (never failed), each block says what it
// misses, no draft generation is recorded for the pass, and promote is
// refused with the incomplete blocks named.
func TestM26IncompleteTableAndFrontendDoNotFailTheDraft(t *testing.T) {
	e := newDraftEnv(t)
	e.draftApplied()
	art := e.zipArtifact("<h1>shop</h1>")
	gensBefore := len(e.draftGenerations())
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable, `{"id":"t-customers","name":"customers"}`)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
		model.NodeAdd{Kind: "frontend", Slug: "fresh", Config: json.RawMessage(`{}`)},
	)
	data, web, fresh := res.IDs[0], res.IDs[1], res.IDs[2]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"tables":["orders"],"mode":"readwrite"}`)})
	e.waitFor("incomplete", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "incomplete" && st.Revision == e.head()
	})

	var st struct {
		State  string `json:"state"`
		Blocks []struct {
			ID, State, Message string
		} `json:"blocks"`
	}
	code, body, _ := e.get(e.planURL(""))
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.State != "incomplete" {
		t.Fatalf("GET plan = %d %s", code, body)
	}
	want := map[string][2]string{
		data:  {"incomplete", `Table "customers" needs a column.`},
		fresh: {"incomplete", "Frontend needs a source: a zip upload, a Git repository or a release URL."},
		web:   {"applied", ""},
	}
	for _, b := range st.Blocks {
		if w, ok := want[b.ID]; ok && (b.State != w[0] || b.Message != w[1]) {
			t.Errorf("block %s = %s %q, want %s %q", b.ID, b.State, b.Message, w[0], w[1])
		}
	}
	if got := e.columns("orders"); len(got) != 1 {
		t.Fatalf("orders columns = %v", got)
	}
	if got := e.columns("customers"); len(got) != 0 {
		t.Fatalf("customers exists: %v", got)
	}
	if code, body, _ := e.get(e.apps + "/draft/web/data/tables/orders"); code != 200 {
		t.Fatalf("Data API = %d %q", code, body)
	}
	if code, body, _ := e.get(e.apps + "/draft/web/"); code != 200 || !strings.Contains(body, "<h1>shop</h1>") {
		t.Fatalf("site = %d %q", code, body)
	}
	if n := len(e.draftGenerations()); n != gensBefore {
		t.Fatalf("an incomplete pass recorded a draft generation: %d, was %d", n, gensBefore)
	}

	plan := e.promotePlan()
	problems, _ := plan["problems"].([]any)
	if plan["id"] != nil && plan["id"] != "" || len(problems) != 2 || !strings.Contains(plan["text"].(string), "incomplete blocks") {
		t.Fatalf("promote plan = %v", plan)
	}

	// Adding the column completes the model: the draft applies and records it.
	e.apply(model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, `{"id":"t-customers","name":"customers","columns":[{"id":"c-name","name":"name","type":"text","nullable":true}]}`)})
	e.apply(model.NodeRemove{ID: fresh})
	e.draftApplied()
	if got := e.columns("customers"); len(got) != 1 {
		t.Fatalf("customers columns = %v", got)
	}
	if n := len(e.draftGenerations()); n != gensBefore+1 {
		t.Fatalf("draft generations = %d, want %d", n, gensBefore+1)
	}
}

// Issue #113: removing every column of a table that exists is not an editing
// state. The data block fails with what to do, the table and its rows stay,
// nothing waits for a confirmation, and the Data API still serves the table.
func TestM26RemovingEveryColumnKeepsTheTable(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)}, model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("x"))})
	data, web := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	e.draftApplied()
	if _, err := e.draftDB().Exec(`INSERT INTO orders (amount) VALUES (7)`); err != nil {
		t.Fatal(err)
	}

	e.apply(model.NodeConfigure{ID: data, Patch: tablesConfig(`{"id":"t-orders","name":"orders","columns":[]}`)})
	e.waitFor("failed", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "failed" && st.Revision == e.head()
	})
	st := e.app.draft.loop.Status()
	for _, b := range st.Blocks {
		if b.ID == data && (b.State != "failed" || !strings.HasPrefix(b.Message, `Table "orders" needs a column. It holds data, so the draft keeps it and its data but does not serve it`)) {
			t.Fatalf("block = %+v", b)
		}
	}
	var n int
	if err := e.draftDB().QueryRow(`SELECT count(*) FROM orders`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v", n, err)
	}
	// Not served (review F1): the Data API knows only the current complete
	// tables, so its old columns and access rules grant nothing. The table is
	// unknown to it, as if it did not exist yet.
	if code, body, _ := e.get(e.apps + "/draft/web/data/tables/orders"); code != 404 || !strings.Contains(body, `"unknown table"`) {
		t.Fatalf("Data API for the incomplete table = %d %q, want 404 unknown table", code, body)
	}
}

// Issue #113, review F1: a logic block whose data-api edge grants every table
// does not wait for a new table without a column. Its policy grants the
// complete tables, so the block applies as it is: its HTTP route answers,
// its schedule stays registered, and only the data block reads incomplete.
func TestM26LogicDoesNotWaitForAnIncompleteTable(t *testing.T) {
	e := newDraftEnv(t)
	data, api, _ := e.logicBlocks()
	e.apply(model.NodeAdd{Kind: "trigger.schedule", Parent: api, Slug: "tick", Config: json.RawMessage(`{"cron":"0 3 * * *"}`)})
	e.waitApplied()
	if code, body, _ := e.get(e.apps + "/draft/api/items"); code != 200 {
		t.Fatalf("GET /draft/api/items = %d %s", code, body)
	}

	e.apply(model.NodeConfigure{ID: data, Patch: tablesConfig(itemsTable, `{"id":"t-customers","name":"customers"}`)})
	e.waitFor("incomplete", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "incomplete" && st.Revision == e.head()
	})
	for _, b := range e.app.draft.loop.Status().Blocks {
		if b.ID == api && b.State != "applied" {
			t.Fatalf("logic block = %+v", b)
		}
	}
	if code, body, _ := e.get(e.apps + "/draft/api/items"); code != 200 {
		t.Fatalf("route = %d %s", code, body)
	}
	jobs, err := e.app.draft.cron.Observe(context.Background(), "draft")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("schedules = %v, %v", jobs, err)
	}
}

// Issue #117: clearing a schedule's cron makes the logic block incomplete,
// not the draft failed. The HTTP trigger keeps answering, and the old
// schedule runs nothing: the adapter keeps its job (the #113 rule keeps what
// an adapter deployed), but the logic runtime no longer knows the trigger.
func TestM26ScheduleWithoutCronIsIncomplete(t *testing.T) {
	e := newDraftEnv(t)
	_, api, _ := e.logicBlocks()
	tick := e.apply(model.NodeAdd{Kind: "trigger.schedule", Parent: api, Slug: "tick", Config: json.RawMessage(`{"cron":"0 3 * * *"}`)}).IDs[0]
	e.waitApplied()

	e.apply(model.NodeConfigure{ID: tick, Patch: json.RawMessage(`{"cron":null}`)})
	e.waitFor("incomplete", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "incomplete" && st.Revision == e.head()
	})
	for _, b := range e.app.draft.loop.Status().Blocks {
		if b.ID == api && (b.State != "incomplete" || b.Message != "Schedule needs a cron expression.") {
			t.Fatalf("logic block = %+v", b)
		}
	}
	if code, body, _ := e.get(e.apps + "/draft/api/items"); code != 200 {
		t.Fatalf("route = %d %s", code, body)
	}
	before := len(e.app.draft.logic.Runs(api))
	e.app.draft.logic.Fire(context.Background(), api, tick, e.app.draft.logic.Generation())
	if n := len(e.app.draft.logic.Runs(api)); n != before {
		t.Fatalf("the cleared schedule ran: %d runs, was %d", n, before)
	}

	e.apply(model.NodeConfigure{ID: tick, Patch: json.RawMessage(`{"cron":"0 4 * * *"}`)})
	e.waitApplied()
	jobs, err := e.app.draft.cron.Observe(context.Background(), "draft")
	if err != nil || len(jobs) != 1 || !strings.Contains(string(jobs[0].Spec), "0 4 * * *") {
		t.Fatalf("schedules = %v, %v", jobs, err)
	}
}
