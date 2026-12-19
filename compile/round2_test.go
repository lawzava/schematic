package compile_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	compiler "github.com/lawzava/schematic/compile"
)

func specObject(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestSQLiteReferencesUseStableIDs(t *testing.T) {
	m := story()
	orders := specObject(t, resource(t, m, stack(), environment("draft"), "data/table.orders-id").Spec)
	index := orders["indexes"].([]any)[0].(map[string]any)
	wantColumns := []any{map[string]any{"id": "order-customer", "name": "customer_id"}}
	if !reflect.DeepEqual(index["columns"], wantColumns) {
		t.Errorf("index columns = %v, want %v", index["columns"], wantColumns)
	}
	ref := orders["columns"].([]any)[1].(map[string]any)["ref"]
	wantRef := map[string]any{"tableId": "customers-id", "columnId": "customer-id", "name": "customers.id"}
	if !reflect.DeepEqual(ref, wantRef) {
		t.Errorf("reference = %v, want %v", ref, wantRef)
	}
	customers := specObject(t, resource(t, m, stack(), environment("draft"), "data/table.customers-id").Spec)
	userRef := customers["columns"].([]any)[2].(map[string]any)["ref"]
	if !reflect.DeepEqual(userRef, map[string]any{"nodeId": "users", "name": "users.user"}) {
		t.Errorf("users reference lacks stable node ID: %v", userRef)
	}
}

func TestSQLiteRejectsMissingReferences(t *testing.T) {
	for _, ref := range []string{"missing.id", "customers.missing", "users.missing", "not-a-reference"} {
		t.Run(ref, func(t *testing.T) {
			m := story()
			m.Nodes[2].Config = bytes.ReplaceAll(m.Nodes[2].Config, []byte(`"ref":"customers.id"`), []byte(`"ref":"`+ref+`"`))
			g, problems := compiler.Compile(m, stack(), environment("draft"))
			if len(g.Resources) != 0 || len(problems) == 0 || !strings.Contains(problems[0].Message, ref) {
				t.Fatalf("graph=%+v problems=%+v", g, problems)
			}
		})
	}
}

// M2.1 preserves identities for M2.2 to plan data-preserving renames.
func TestM2TableAndColumnRenamePreservesIdentity(t *testing.T) {
	m := story()
	a, problems := compiler.Compile(m, stack(), environment("draft"))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, replacement := range [][2]string{
		{`"name":"customers"`, `"name":"clients"`},
		{`"name":"id"`, `"name":"key"`},
		{`"ref":"customers.id"`, `"ref":"clients.key"`},
		{`"name":"customer_id"`, `"name":"client_id"`},
		{`"columns":["customer_id"]`, `"columns":["client_id"]`},
	} {
		m.Nodes[2].Config = bytes.ReplaceAll(m.Nodes[2].Config, []byte(replacement[0]), []byte(replacement[1]))
	}
	m.Edges[1].Config = bytes.ReplaceAll(m.Edges[1].Config, []byte(`"customers"`), []byte(`"clients"`))
	b, problems := compiler.Compile(m, stack(), environment("draft"))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if reflect.DeepEqual(a, b) {
		t.Fatal("rename did not change names")
	}
	for _, graph := range []*compiler.ResourceGraph{&a, &b} {
		for i := range graph.Resources {
			var spec any
			if err := json.Unmarshal(graph.Resources[i].Spec, &spec); err != nil {
				t.Fatal(err)
			}
			removeNames(spec)
			var err error
			graph.Resources[i].Spec, err = json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("rename changed fields other than names:\nbefore=%s\nafter=%s", mustJSON(t, a), mustJSON(t, b))
	}
}

func removeNames(value any) {
	switch v := value.(type) {
	case map[string]any:
		delete(v, "name")
		for _, child := range v {
			removeNames(child)
		}
	case []any:
		for _, child := range v {
			removeNames(child)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGrantSQLiteNames(t *testing.T) {
	m := story()
	m.Edges[1].Config = json.RawMessage(`{"tables":["CUSTOMERS","Orders"],"mode":"read"}`)
	got := resource(t, m, stack(), environment("draft"), "frontend/access.front-data")
	want := `{"consumer":"frontend","data":"data","mode":"read","tables":["customers-id","orders-id"],"users":"users"}`
	if string(got.Spec) != want {
		t.Fatalf("grant = %s, want %s", got.Spec, want)
	}
}

func TestGrantDoesNotFoldUnicodeNames(t *testing.T) {
	m := story()
	m.Nodes[2].Config = bytes.ReplaceAll(m.Nodes[2].Config, []byte(`"name":"customers"`), []byte(`"name":"Ä"`))
	m.Nodes[2].Config = bytes.ReplaceAll(m.Nodes[2].Config, []byte(`"ref":"customers.id"`), []byte(`"ref":"Ä.id"`))
	m.Edges[1].Config = json.RawMessage(`{"tables":["ä"],"mode":"read"}`)
	g, problems := compiler.Compile(m, stack(), environment("draft"))
	if len(g.Resources) != 0 || len(problems) == 0 || !strings.Contains(problems[0].Message, "ä") {
		t.Fatalf("Unicode names folded: graph=%+v problems=%+v", g, problems)
	}
}

func TestGrantMissingTableProblem(t *testing.T) {
	for _, name := range []string{"missing", "CUSTOMERS-missing"} {
		m := story()
		m.Edges[1].Config = json.RawMessage(`{"tables":["` + name + `"],"mode":"read"}`)
		g, problems := compiler.Compile(m, stack(), environment("draft"))
		if len(g.Resources) != 0 || len(problems) == 0 {
			t.Fatalf("graph=%+v problems=%+v", g, problems)
		}
		if !strings.Contains(problems[0].Message, "front-data") || !strings.Contains(problems[0].Message, name) {
			t.Fatalf("missing edge/name context: %+v", problems)
		}
	}
}

func TestEmptyTableAndColumnIDProblems(t *testing.T) {
	for _, id := range []string{"customers-id", "customer-id"} {
		t.Run(id, func(t *testing.T) {
			m := story()
			m.Nodes[2].Config = bytes.ReplaceAll(m.Nodes[2].Config, []byte(`"id":"`+id+`"`), []byte(`"id":""`))
			g, problems := compiler.Compile(m, stack(), environment("draft"))
			if len(g.Resources) != 0 || len(problems) == 0 || problems[0].NodeID != "data" || !strings.Contains(problems[0].Message, "/id") {
				t.Fatalf("graph=%+v problems=%+v", g, problems)
			}
		})
	}
}

func TestM2EnvironmentGraphsDifferOnlyInRouting(t *testing.T) {
	m := story()
	s := stack()
	s.Settings = compiler.Settings{DraftPathPrefix: "/preview", ProdPathPrefix: "/live"}
	graphs := make([]compiler.ResourceGraph, 0, 2)
	for _, env := range []string{"draft", "prod"} {
		g, problems := compiler.Compile(m, s, environment(env))
		if len(problems) != 0 {
			t.Fatal(problems)
		}
		if g.Environment != env {
			t.Fatalf("environment = %q, want %q", g.Environment, env)
		}
		prefix := "/preview"
		if env == "prod" {
			prefix = "/live"
		}
		routes := 0
		for i := range g.Resources {
			r := &g.Resources[i]
			if r.Kind != "route" {
				continue
			}
			routes++
			spec := specObject(t, r.Spec)
			path, ok := spec["pathPrefix"].(string)
			if !ok || !strings.HasPrefix(path, prefix+"/") {
				t.Fatalf("%s route %s: %v", env, r.Key, spec)
			}
			spec["pathPrefix"] = strings.TrimPrefix(path, prefix)
			r.Spec = mustJSON(t, spec)
		}
		if routes != 2 {
			t.Fatalf("routes = %d, want 2", routes)
		}
		g.Environment = ""
		graphs = append(graphs, g)
	}
	if !reflect.DeepEqual(graphs[0], graphs[1]) {
		t.Fatalf("environment leaked outside route prefixes: draft=%s prod=%s", mustJSON(t, graphs[0]), mustJSON(t, graphs[1]))
	}
}
