package main

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

var update = flag.Bool("update", false, "rewrite golden files")

func fixtureSnapshot() *model.Snapshot {
	return &model.Snapshot{
		ProjectID: "proj-1",
		Revision:  7,
		Nodes: []model.Node{
			{ID: "n-data", ProjectID: "proj-1", Kind: "data", KindVersion: 1, Slug: "shop", DisplayName: "Shop data", Intent: "keeps orders",
				Config: json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-amount","name":"amount","type":"integer"}]}]}`)},
			{ID: "n-web", ProjectID: "proj-1", Kind: "frontend", KindVersion: 1, Slug: "web", DisplayName: "Web", Intent: "the site",
				Config: json.RawMessage(`{"source":{"type":"zip","upload":"` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `"}}`)},
			{ID: "n-logic", ProjectID: "proj-1", Kind: "logic", KindVersion: 1, Slug: "jobs", Config: json.RawMessage(`{}`)},
			{ID: "n-trig", ProjectID: "proj-1", ParentID: "n-logic", Kind: "trigger.http", KindVersion: 1, Slug: "hook", Config: json.RawMessage(`{"method":"POST","path":"/hook"}`)},
		},
		Edges: []model.Edge{
			{ID: "e-1", ProjectID: "proj-1", FromNode: "n-web", FromPort: "data-api", ToNode: "n-data", ToPort: "data-api", Config: json.RawMessage(`{"mode":"read"}`)},
		},
	}
}

// M2.6: the one converter from the model to compiler input. Presentational
// fields (display name, intent, layout) never reach the compiler.
func TestM26ConverterGolden(t *testing.T) {
	got := toCompileSnapshot(fixtureSnapshot(), kinds.New())
	if got.Registry == nil {
		t.Fatal("converter dropped the registry")
	}
	raw, err := json.MarshalIndent(got, "", "  ") // Registry is excluded from JSON
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join("testdata", "snapshot.golden.json")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(raw) {
		t.Fatalf("converter output differs from golden (run with -update):\n%s", raw)
	}
}

func TestM26ConverterCopiesConfig(t *testing.T) {
	in := fixtureSnapshot()
	got := toCompileSnapshot(in, kinds.New())
	got.Nodes[0].Config[0] = 'X'
	got.Edges[0].Config[0] = 'X'
	if in.Nodes[0].Config[0] != '{' || in.Edges[0].Config[0] != '{' {
		t.Fatal("the compile snapshot aliases the model's config bytes")
	}
}

// The converted fixture is a valid system: it compiles for the draft.
func TestM26ConvertedFixtureCompiles(t *testing.T) {
	g, problems := compile.Compile(toCompileSnapshot(fixtureSnapshot(), kinds.New()), compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft", Values: map[string]string{"dataApiBase": "x"}})
	if len(problems) != 0 {
		t.Fatalf("fixture does not compile: %v", problems)
	}
	if g.Environment != "draft" {
		t.Fatalf("graph = %+v", g)
	}
}
