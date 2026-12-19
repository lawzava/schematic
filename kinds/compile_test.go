package kinds_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// Adding compilation to a registered kind must not require another catalog in
// compile. This also checks canonicalization at the public compiler boundary.
func TestRegisteredKindCompiles(t *testing.T) {
	r := kinds.NewRegistry()
	d := testDefinition("test")
	d.Build = func(n model.Node, m kinds.ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
		if s.Version != compile.StackVersion || env.Name != "draft" {
			t.Error("stack or environment not forwarded")
		}
		if self, ok := m.Node(n.ID); !ok || self.ID != n.ID {
			t.Error("read-only node view not forwarded")
		}
		return []compile.Resource{
			{Key: n.ID + "/z", Owner: n.ID, Kind: "test", Spec: json.RawMessage(`{"z":{"b":2,"a":1},"a":9007199254740993}`), DependsOn: []string{n.ID + "/a", n.ID + "/a"}},
			{Key: n.ID + "/a", Owner: n.ID, Kind: "test", Spec: json.RawMessage(`{}`)},
		}, nil
	}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	m := compile.Snapshot{Registry: r, Nodes: []compile.Node{{ID: "node", Kind: "test", KindVersion: 1, Config: json.RawMessage(`{}`)}}}
	g, p := compile.Compile(m, compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	if len(p) != 0 {
		t.Fatal(p)
	}
	if len(g.Resources) != 2 || g.Resources[0].Key != "node/a" || string(g.Resources[1].Spec) != `{"a":9007199254740993,"z":{"a":1,"b":2}}` {
		t.Fatalf("resources = %+v", g.Resources)
	}
	if !slices.Equal(g.Edges, []compile.Dependency{{From: "node/z", To: "node/a"}}) {
		t.Fatalf("edges = %+v", g.Edges)
	}
}
