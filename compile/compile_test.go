package compile_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"slices"
	"sync"
	"testing"

	compiler "github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
)

var update = flag.Bool("update", false, "regenerate compiler golden files")

func node(id, kind, parent, slug, config string) compiler.Node {
	return compiler.Node{ID: id, Kind: kind, KindVersion: 1, ParentID: parent, Slug: slug, Config: json.RawMessage(config)}
}

func story() compiler.Snapshot {
	return compiler.Snapshot{ProjectID: "project-story", Registry: kinds.New(), Nodes: []compiler.Node{
		node("frontend", "frontend", "", "shop", `{"source":{"type":"release","url":"https://example.invalid/shop","asset":"site.zip"}}`),
		node("users", "users", "", "users", `{}`),
		node("data", "data", "", "data", `{"tables":[{"id":"customers-id","name":"customers","columns":[{"id":"customer-id","name":"id","type":"text","primary":true},{"id":"customer-email","name":"email","type":"text","unique":true},{"id":"customer-user","name":"user_id","type":"text","ref":"users.user"}],"access":{"read":"owner","write":"owner"}},{"id":"orders-id","name":"orders","columns":[{"id":"order-id","name":"id","type":"text","primary":true},{"id":"order-customer","name":"customer_id","type":"text","ref":"customers.id"},{"id":"order-amount","name":"amount_cents","type":"integer"},{"id":"order-status","name":"status","type":"text","default":"'pending'"},{"id":"order-paid","name":"paid","type":"boolean","default":false}],"indexes":[{"id":"order-customer-index","name":"by_customer","columns":["customer_id"]}],"access":{"read":"owner","write":"logic-only"}}]}`),
		node("report", "logic", "", "nightly-report", `{}`),
		node("night", "trigger.schedule", "report", "every-night", `{"cron":"0 2 * * *"}`),
		node("http", "trigger.http", "report", "run", `{"path":"/run","method":"POST"}`),
		node("code", "step.code", "report", "build-report", `{"source":"package main"}`),
		node("email", "integration", "", "email", `{"preset":"email","from":"app@example.test","credentials":{"apiKey":"MAIL_KEY"}}`),
	}, Edges: []compiler.Edge{
		{ID: "front-users", FromNode: "frontend", FromPort: "identity", ToNode: "users", ToPort: "identity", Config: json.RawMessage(`{}`)},
		{ID: "front-data", FromNode: "frontend", FromPort: "data-api", ToNode: "data", ToPort: "data-api", Config: json.RawMessage(`{"tables":["customers","orders"],"mode":"readwrite"}`)},
		{ID: "data-users", FromNode: "data", FromPort: "identity", ToNode: "users", ToPort: "identity", Config: json.RawMessage(`{}`)},
		{ID: "report-data", FromNode: "report", FromPort: "data-api", ToNode: "data", ToPort: "data-api", Config: json.RawMessage(`{"tables":["orders"],"mode":"read"}`)},
		{ID: "report-email", FromNode: "report", FromPort: "outbound", ToNode: "email", ToPort: "outbound", Config: json.RawMessage(`{}`)},
	}}
}

func stack() compiler.Stack { return compiler.Stack{Version: compiler.StackVersion} }
func environment(name string) compiler.EnvView {
	return compiler.EnvView{Name: name, Values: map[string]string{"PUBLIC_API": "non-secret-value-must-not-be-embedded", "FEATURE": "enabled"}}
}
func encoded(t *testing.T, m compiler.Snapshot, env string) []byte {
	t.Helper()
	graph, problems := compiler.Compile(m, stack(), environment(env))
	if len(problems) != 0 {
		t.Fatalf("compile: %+v", problems)
	}
	b, err := json.MarshalIndent(graph, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestM4WeekOneGolden(t *testing.T) {
	for _, env := range []string{"draft", "prod"} {
		t.Run(env, func(t *testing.T) {
			got := encoded(t, story(), env)
			path := "testdata/week-one-" + env + ".golden.json"
			if *update {
				if err := os.WriteFile(path, got, 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("golden mismatch %s; regenerate with go test ./compile -update", path)
			}
			if bytes.Contains(got, []byte("non-secret-value")) || !bytes.Contains(got, []byte(`"MAIL_KEY"`)) {
				t.Fatal("environment value leaked, or the credential name is missing")
			}
		})
	}
}

func TestM4DeterministicConcurrent(t *testing.T) {
	m := story()
	before, _ := json.Marshal(m)
	want := encoded(t, m, "draft")
	if !bytes.Equal(want, encoded(t, m, "draft")) {
		t.Fatal("repeat differs")
	}
	var results [2][]byte
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = encoded(t, m, "draft") })
	}
	wg.Wait()
	for _, got := range results {
		if !bytes.Equal(want, got) {
			t.Fatal("concurrent compile differs")
		}
	}
	after, _ := json.Marshal(m)
	if !bytes.Equal(before, after) {
		t.Fatal("snapshot mutated")
	}
	slices.Reverse(m.Nodes)
	slices.Reverse(m.Edges)
	if !bytes.Equal(want, encoded(t, m, "draft")) {
		t.Fatal("input ordering leaked")
	}
}

func TestResourceContract(t *testing.T) {
	graph, problems := compiler.Compile(story(), stack(), environment("draft"))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	want := map[string]string{"data/table.customers-id": "sqlite.table", "data/table.orders-id": "sqlite.table", "email/preset": "integration.preset", "frontend/access.front-data": "access.policy", "frontend/route": "route", "frontend/site": "static.site", "report/access.report-data": "access.policy", "report/graph": "logic.graph", "report/http.http": "route", "report/schedule.night": "schedule", "report/step.code": "logic.step", "frontend/identity.front-users": "auth.binding", "users/auth": "users.auth"}
	if len(graph.Resources) != len(want) {
		t.Fatalf("resources = %+v", graph.Resources)
	}
	for _, r := range graph.Resources {
		if want[r.Key] != r.Kind {
			t.Errorf("resource %s kind %s", r.Key, r.Kind)
		}
		if r.Owner == "" || !json.Valid(r.Spec) {
			t.Errorf("invalid resource %+v", r)
		}
	}
	if len(graph.Edges) != 8 {
		t.Fatalf("dependencies = %+v", graph.Edges)
	}
	var table map[string]any
	for _, r := range graph.Resources {
		if r.Key == "data/table.orders-id" {
			json.Unmarshal(r.Spec, &table)
		}
	}
	columns := table["columns"].([]any)
	for _, c := range columns {
		c := c.(map[string]any)
		if c["id"] == "order-paid" && (c["type"] != "INTEGER" || c["default"] != false) {
			t.Fatalf("boolean/default lost: %v", c)
		}
	}
}

func TestStableResourceIdentity(t *testing.T) {
	m := story()
	a, _ := compiler.Compile(m, stack(), environment("draft"))
	m.Nodes[2].Config = bytes.ReplaceAll(m.Nodes[2].Config, []byte(`"name":"amount_cents"`), []byte(`"name":"total_cents"`))
	m.Nodes[0].Slug = "renamed-shop"
	b, p := compiler.Compile(m, stack(), environment("draft"))
	if len(p) > 0 {
		t.Fatal(p)
	}
	for i := range a.Resources {
		if a.Resources[i].Key != b.Resources[i].Key {
			t.Fatal("rename changed resource identity")
		}
	}
}

func TestRejectedInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*compiler.Snapshot, *compiler.Stack, *compiler.EnvView)
	}{
		{"missing registry", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) { m.Registry = nil }},
		{"unknown stack", func(_ *compiler.Snapshot, s *compiler.Stack, _ *compiler.EnvView) { s.Version = "future" }},
		{"empty stack", func(_ *compiler.Snapshot, s *compiler.Stack, _ *compiler.EnvView) { s.Version = "" }},
		{"unknown environment", func(_ *compiler.Snapshot, _ *compiler.Stack, e *compiler.EnvView) { e.Name = "test" }},
		{"duplicate node", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) {
			m.Nodes = append(m.Nodes, m.Nodes[0])
		}},
		{"missing endpoint", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) { m.Edges[0].ToNode = "missing" }},
		{"invalid grant", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) {
			m.Edges[1].Config = json.RawMessage(`{"tables":["missing"]}`)
		}},
		{"unknown kind", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) { m.Nodes[0].Kind = "unknown" }},
		{"unsupported kind version", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) { m.Nodes[0].KindVersion = 2 }},
		{"malformed config", func(m *compiler.Snapshot, _ *compiler.Stack, _ *compiler.EnvView) {
			m.Nodes[0].Config = json.RawMessage(`{"source":false}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, s, e := story(), stack(), environment("draft")
			tc.mutate(&m, &s, &e)
			g, p := compiler.Compile(m, s, e)
			if len(p) == 0 || len(g.Resources) != 0 {
				t.Fatalf("graph=%+v problems=%+v", g, p)
			}
		})
	}
}

func resource(t *testing.T, m compiler.Snapshot, s compiler.Stack, env compiler.EnvView, key string) compiler.Resource {
	t.Helper()
	g, p := compiler.Compile(m, s, env)
	if len(p) > 0 {
		t.Fatal(p)
	}
	for _, r := range g.Resources {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("missing resource %s", key)
	return compiler.Resource{}
}

func TestGrantDefaultsAndEmptyScope(t *testing.T) {
	for _, tc := range []struct{ config, want string }{
		{``, `{"consumer":"frontend","data":"data","mode":"read","tables":["customers-id","orders-id"],"users":"users"}`},
		{`{}`, `{"consumer":"frontend","data":"data","mode":"read","tables":["customers-id","orders-id"],"users":"users"}`},
		{`{"tables":[],"mode":"write"}`, `{"consumer":"frontend","data":"data","mode":"write","tables":[],"users":"users"}`},
	} {
		m := story()
		m.Edges[1].Config = json.RawMessage(tc.config)
		got := resource(t, m, stack(), environment("draft"), "frontend/access.front-data")
		if string(got.Spec) != tc.want {
			t.Fatalf("grant %s: %s", tc.config, got.Spec)
		}
	}
}

func TestEnvironmentRoutingAndStaticConfig(t *testing.T) {
	m := story()
	s := stack()
	s.Settings = compiler.Settings{DraftPathPrefix: "/preview", ProdPathPrefix: "/live"}
	for _, tc := range []struct{ env, prefix string }{{"draft", "/preview"}, {"prod", "/live"}} {
		got := resource(t, m, s, environment(tc.env), "frontend/route")
		if string(got.Spec) != `{"domain":"","pathPrefix":"`+tc.prefix+`/shop/","site":"frontend/site"}` {
			t.Fatal(string(got.Spec))
		}
	}
	a := resource(t, m, s, environment("draft"), "frontend/site")
	e := environment("draft")
	e.Values["FEATURE"] = "different-public-value"
	b := resource(t, m, s, e, "frontend/site")
	if !bytes.Equal(a.Spec, b.Spec) {
		t.Fatal("public values embedded in static site")
	}
}

func TestSQLiteTypesAndNumericDefaults(t *testing.T) {
	m := story()
	m.Edges = nil
	m.Nodes = []compiler.Node{node("data", "data", "", "data", `{"tables":[{"id":"t","name":"test","columns":[{"id":"a","name":"a","type":"real"},{"id":"b","name":"b","type":"blob"},{"id":"c","name":"c","type":"integer","default":9007199254740993}]}]}`)}
	got := resource(t, m, stack(), environment("draft"), "data/table.t")
	want := `{"columns":[{"id":"a","name":"a","nullable":false,"primary":false,"type":"REAL","unique":false},{"id":"b","name":"b","nullable":false,"primary":false,"type":"BLOB","unique":false},{"default":9007199254740993,"id":"c","name":"c","nullable":false,"primary":false,"type":"INTEGER","unique":false}],"id":"t","indexes":[],"name":"test"}`
	if string(got.Spec) != want {
		t.Fatal(string(got.Spec))
	}
}

func TestM4ProblemsAreDeterministic(t *testing.T) {
	m := story()
	m.Nodes[0].Config = json.RawMessage(`{"source":false}`)
	m.Nodes[4].Config = json.RawMessage(`{}`)
	_, a := compiler.Compile(m, stack(), environment("draft"))
	slices.Reverse(m.Nodes)
	slices.Reverse(m.Edges)
	_, b := compiler.Compile(m, stack(), environment("draft"))
	if len(a) == 0 || !slices.Equal(a, b) {
		t.Fatalf("a=%+v b=%+v", a, b)
	}
}

func TestSQLiteRejectsAmbiguousNames(t *testing.T) {
	for _, config := range []string{
		`{"tables":[{"id":"t","name":"things","columns":[{"id":"c","name":"id","type":"text"},{"id":"d","name":"ID","type":"text"}]}]}`,
		`{"tables":[{"id":"t","name":"Orders","columns":[{"id":"c","name":"id","type":"text"}]},{"id":"u","name":"orders","columns":[{"id":"d","name":"id","type":"text"}]}]}`,
		// A table without a column is incomplete, not invalid (issue #113):
		// see TestM26IncompleteTableWaitsAndTheRestCompiles.
	} {
		m := story()
		m.Edges = nil
		m.Nodes = []compiler.Node{node("data", "data", "", "data", config)}
		g, p := compiler.Compile(m, stack(), environment("draft"))
		if len(p) == 0 || len(g.Resources) != 0 {
			t.Errorf("invalid SQLite schema accepted: %s", config)
		}
	}
}
