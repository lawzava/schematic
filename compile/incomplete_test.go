package compile_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	compiler "github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
)

// incompleteStory is a data block with a table that has no column yet next to
// a complete one, a logic block whose data-api edge grants every table (so it
// waits for the new table), and one whose edge grants the complete table only.
func incompleteStory() compiler.Snapshot {
	return compiler.Snapshot{ProjectID: "project-incomplete", Registry: kinds.New(), Nodes: []compiler.Node{
		node("data", "data", "", "data", `{"tables":[{"id":"customers-id","name":"customers"},{"id":"orders-id","name":"orders","columns":[{"id":"order-id","name":"id","type":"text","primary":true}]}]}`),
		node("all", "logic", "", "all-tables", `{}`),
		node("all-run", "trigger.http", "all", "run", `{"path":"/run"}`),
		node("some", "logic", "", "orders-only", `{}`),
		node("some-run", "trigger.http", "some", "run", `{"path":"/run"}`),
	}, Edges: []compiler.Edge{
		{ID: "all-data", FromNode: "all", FromPort: "data-api", ToNode: "data", ToPort: "data-api", Config: json.RawMessage(`{}`)},
		{ID: "some-data", FromNode: "some", FromPort: "data-api", ToNode: "data", ToPort: "data-api", Config: json.RawMessage(`{"tables":["orders"]}`)},
	}}
}

// TestM26IncompleteTableWaitsAndTheRestCompiles: a table without a column is
// an editing state, not a problem. The complete table and the other blocks
// compile. An access policy never waits for it (review F1): it is compiled
// from the current grant, restricted to the complete tables, so a grant is
// never broader than the model and never held back.
func TestM26IncompleteTableWaitsAndTheRestCompiles(t *testing.T) {
	g, problems := compiler.Compile(incompleteStory(), stack(), environment("draft"))
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	keys := []string{}
	specs := map[string]string{}
	for _, r := range g.Resources {
		keys = append(keys, r.Key)
		specs[r.Key] = string(r.Spec)
	}
	for _, want := range []string{"data/table.orders-id", "some/access.some-data", "some/http.some-run", "all/graph", "all/access.all-data", "all/http.all-run"} {
		if !slices.Contains(keys, want) {
			t.Errorf("resource %s missing from %v", want, keys)
		}
	}
	if slices.Contains(keys, "data/table.customers-id") {
		t.Error("the incomplete table is in the graph")
	}
	if got := specs["all/access.all-data"]; got != `{"consumer":"all","data":"data","mode":"read","tables":["orders-id"]}` {
		t.Errorf("all-tables policy = %s, want only the complete table", got)
	}
	const root = `Table "customers" needs a column.`
	want := []compiler.Incomplete{
		{Key: "data/table.customers-id", Kind: "sqlite.table", Owner: "data", Message: root, Safety: &compiler.Safety{DataBearing: true}},
	}
	if got, _ := json.Marshal(g.Incomplete); string(got) != string(must(json.Marshal(want))) {
		t.Fatalf("incomplete = %s\nwant %s", got, must(json.Marshal(want)))
	}
	for _, e := range g.Edges {
		for _, inc := range want {
			if e.From == inc.Key || e.To == inc.Key {
				t.Errorf("edge %+v names incomplete %s", e, inc.Key)
			}
		}
	}
	// Deterministic, whatever the input order (M4).
	m := incompleteStory()
	slices.Reverse(m.Nodes)
	slices.Reverse(m.Edges)
	h, _ := compiler.Compile(m, stack(), environment("draft"))
	if string(must(json.Marshal(g))) != string(must(json.Marshal(h))) {
		t.Fatal("graph depends on input order")
	}
}

// TestM26IncompleteFrontendWithoutSource: a new frontend has no source yet. Its
// site and route wait; the block's message says what is missing once.
func TestM26IncompleteFrontendWithoutSource(t *testing.T) {
	m := compiler.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: []compiler.Node{
		node("web", "frontend", "", "web", `{}`),
		node("data", "data", "", "data", `{"tables":[{"id":"t","name":"t","columns":[{"id":"c","name":"c","type":"text"}]}]}`),
	}}
	g, problems := compiler.Compile(m, stack(), environment("draft"))
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	const msg = "Frontend needs a source: a zip upload, a Git repository or a release URL."
	want := []compiler.Incomplete{
		{Key: "web/route", Kind: "route", Owner: "web", Message: msg, WaitsFor: "web/site"},
		{Key: "web/site", Kind: "static.site", Owner: "web", Message: msg},
	}
	if got := string(must(json.Marshal(g.Incomplete))); got != string(must(json.Marshal(want))) {
		t.Fatalf("incomplete = %s", got)
	}
	if len(g.Resources) != 1 || g.Resources[0].Key != "data/table.t" {
		t.Fatalf("resources = %+v", g.Resources)
	}
}

// A complete graph has no incomplete list, so the goldens stay as they were.
func TestM26CompleteGraphHasNoIncompleteField(t *testing.T) {
	if got := encoded(t, story(), "draft"); bytes.Contains(got, []byte(`"incomplete"`)) {
		t.Fatal("complete graph carries an incomplete field")
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// TestM26IncompleteScheduleWithoutCron (issue #117): a schedule trigger whose
// cron is still empty is an editing state, not a problem. Its schedule waits;
// the logic block's other triggers compile.
func TestM26IncompleteScheduleWithoutCron(t *testing.T) {
	m := compiler.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: []compiler.Node{
		node("api", "logic", "", "api", `{}`),
		node("run", "trigger.http", "api", "run", `{"path":"/run"}`),
		node("tick", "trigger.schedule", "api", "tick", `{"cron":"  "}`),
	}}
	g, problems := compiler.Compile(m, stack(), environment("draft"))
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	want := []compiler.Incomplete{{Key: "api/schedule.tick", Kind: "schedule", Owner: "api", Message: "Schedule needs a cron expression."}}
	if got := string(must(json.Marshal(g.Incomplete))); got != string(must(json.Marshal(want))) {
		t.Fatalf("incomplete = %s", got)
	}
	for _, r := range g.Resources {
		if r.Key == "api/schedule.tick" {
			t.Fatal("the schedule without a cron is in the graph")
		}
	}
	if !slices.ContainsFunc(g.Resources, func(r compiler.Resource) bool { return r.Key == "api/http.run" }) {
		t.Fatalf("resources = %+v", g.Resources)
	}
}
