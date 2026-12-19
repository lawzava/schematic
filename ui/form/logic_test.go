package form

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestLogicEditorOwnership(t *testing.T) {
	m := Model{Nodes: map[string]Block{
		"api":    {ID: "api", Kind: "logic"},
		"db":     {ID: "db", Kind: "data"},
		"step":   {ID: "step", Parent: "api", Kind: "step.call"},
		"nested": {ID: "nested", Parent: "step", Kind: "step.map"},
		"other":  {ID: "other", Parent: "api", Kind: "data"},
		"bad":    {ID: "bad", Parent: "db", Kind: "trigger.http"},
	}}
	for _, tt := range []struct {
		root, id string
		want     bool
	}{
		{"db", "db", true}, {"api", "step", true}, {"api", "nested", false},
		{"api", "db", false}, {"api", "other", false}, {"db", "bad", false},
		{"step", "step", false}, {"step", "nested", false},
	} {
		if _, ok := m.Editor(tt.root, tt.id); ok != tt.want {
			t.Errorf("Editor(%q, %q) = %v", tt.root, tt.id, ok)
		}
	}
	m.Nodes["step"] = Block{ID: "step", Parent: "db", Kind: "step.call"}
	if _, ok := m.Editor("api", "step"); ok {
		t.Error("accepted moved step")
	}
	delete(m.Nodes, "step")
	if _, ok := m.Editor("api", "step"); ok {
		t.Error("accepted deleted step")
	}
}

func TestLogicChildrenFollowFlowAndRefreshLabels(t *testing.T) {
	m, err := ParseModel([]byte(`{"nodes":[
		{"id":"api","kind":"logic"},
		{"id":"a","kind":"trigger.http","parent":"api","displayName":"Vote","slug":"vote","config":{"method":"POST","path":"/vote"}},
		{"id":"b","kind":"trigger.http","parent":"api","slug":"home","config":{}},
		{"id":"x","kind":"step.call","parent":"api","slug":"z"},
		{"id":"y","kind":"step.respond","parent":"api","slug":"a"},
		{"id":"u","kind":"step.code","parent":"api","slug":"alone"},
		{"id":"n","kind":"step.code","parent":"x"},
		{"id":"f","kind":"step.code","parent":"elsewhere"}
	],"edges":[
		{"id":"1","from":"x","fromPort":"in","to":"b","toPort":"out"},
		{"id":"2","from":"y","fromPort":"in","to":"x","toPort":"true"},
		{"id":"3","from":"x","fromPort":"in","to":"y","toPort":"out"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := m.LogicChildren("api")
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{"b", "x", "y", "a", "u"}) {
		t.Fatalf("children: %+v", got)
	}
	if got[0].Route != "GET /" || got[3].Route != "POST /vote" || got[3].Label != "Vote" || got[1].Label != "z" {
		t.Fatalf("labels: %+v", got)
	}
	a := m.Nodes["a"]
	a.Config, a.DisplayName = json.RawMessage(`{"method":"PUT","path":"/new"}`), "Replace"
	m.Nodes["a"] = a
	if c := m.LogicChildren("api")[3]; c.Route != "PUT /new" || c.Label != "Replace" {
		t.Fatalf("stale: %+v", c)
	}
}
