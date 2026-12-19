package delmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

// graph: a frontend linked to a data block with two tables, and a logic block
// with three inner steps (one nested under another) and edges to the data
// block and between its steps.
func graph() ([]Node, []Edge) {
	nodes := []Node{
		{ID: "web", Kind: "frontend", Name: "Web"},
		{ID: "db", Kind: "data", Name: "Shop data", Config: json.RawMessage(`{"tables":[{"id":"t1","name":"orders"},{"id":"t2","name":"customers"}]}`)},
		{ID: "api", Kind: "logic", Name: "Orders API"},
		{ID: "s1", Parent: "api", Kind: "trigger.http", Name: "get"},
		{ID: "s2", Parent: "api", Kind: "step.call", Name: "list"},
		{ID: "s3", Parent: "s2", Kind: "step.map", Name: "nested"},
		{ID: "empty", Kind: "data", Name: "Empty", Config: json.RawMessage(`{}`)},
	}
	edges := []Edge{
		{ID: "e1", From: "web", To: "db", Capability: "data-api"},
		{ID: "e2", From: "api", To: "db", Capability: "data-api"},
		{ID: "e3", From: "s2", To: "s1", Capability: "flow"},
	}
	return nodes, edges
}

func TestBlockPlanNamesWhatGoesWithIt(t *testing.T) {
	nodes, edges := graph()
	p, ok := ForBlock("api", nodes, edges)
	if !ok {
		t.Fatal("no plan for a block that exists")
	}
	if p.Op.Type != "node.remove" || p.Op.Args.(map[string]string)["id"] != "api" {
		t.Fatalf("op %+v", p.Op)
	}
	if p.Question != "Delete “Orders API”?" {
		t.Fatalf("question %q", p.Question)
	}
	// node.remove takes every edge that touches the block or one of its inner
	// steps (model/ops_apply.go): e2 at the block and e3 between two steps,
	// counted once although both its ends go.
	if p.Detail != "This also removes 2 connections and 3 inner steps." {
		t.Fatalf("detail %q", p.Detail)
	}
	if p.Confirm != "Delete block" || p.Button != "Delete block…" {
		t.Fatalf("buttons %q %q", p.Button, p.Confirm)
	}
	if p.Done != "Deleted “Orders API”." {
		t.Fatalf("done %q", p.Done)
	}
}

func TestDataBlockPlanWarnsAboutRows(t *testing.T) {
	nodes, edges := graph()
	p, _ := ForBlock("db", nodes, edges)
	if !strings.HasPrefix(p.Detail, "This also removes 2 connections.") {
		t.Fatalf("detail %q", p.Detail)
	}
	if !strings.Contains(p.Detail, "orders and customers") || !strings.Contains(p.Detail, "Draft · confirm changes") {
		t.Fatalf("a data block with tables must say the tables go and where rows are confirmed: %q", p.Detail)
	}
	p, _ = ForBlock("empty", nodes, edges)
	if p.Detail != "Nothing else is connected to it." {
		t.Fatalf("detail %q", p.Detail)
	}
}

func TestEdgePlan(t *testing.T) {
	nodes, edges := graph()
	p, ok := ForEdge("e1", nodes, edges)
	if !ok || p.Op.Type != "edge.disconnect" || p.Op.Args.(map[string]string)["id"] != "e1" {
		t.Fatalf("plan %+v %v", p, ok)
	}
	if p.Question != "Disconnect Web → Shop data?" || p.Confirm != "Disconnect" || p.Button != "Disconnect…" || p.Done != "Disconnected Web → Shop data." {
		t.Fatalf("plan %+v", p)
	}
	if p.Detail != "Web loses data access to Shop data." {
		t.Fatalf("detail %q", p.Detail)
	}
	if _, ok := ForEdge("missing", nodes, edges); ok {
		t.Fatal("a plan for a missing edge")
	}
	if _, ok := ForBlock("missing", nodes, edges); ok {
		t.Fatal("a plan for a missing block")
	}
	if _, ok := ForBlock("s1", nodes, edges); ok {
		t.Fatal("an inner step is not deleted from the canvas")
	}
}

func TestDeleteKeyOnlyActsOnTheCanvas(t *testing.T) {
	for _, c := range []struct {
		name string
		k    Key
		want bool
	}{
		{"delete on the page", Key{Key: "Delete", Target: Page}, true},
		{"backspace on the canvas", Key{Key: "Backspace", Target: Canvas}, true},
		{"in a text field", Key{Key: "Backspace", Target: Field}, false},
		{"on a button", Key{Key: "Delete", Target: Control}, false},
		{"other key", Key{Key: "d", Target: Page}, false},
		{"with a modifier", Key{Key: "Delete", Target: Page, Mod: true}, false},
		{"held down", Key{Key: "Delete", Target: Page, Repeat: true}, false},
		{"while composing", Key{Key: "Backspace", Target: Canvas, Composing: true}, false},
		{"under a dialog", Key{Key: "Delete", Target: Page, Dialog: true}, false},
	} {
		if got := DeleteKey(c.k); got != c.want {
			t.Errorf("%s: DeleteKey = %v, want %v", c.name, got, c.want)
		}
	}
}
