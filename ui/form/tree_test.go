package form

import (
	"strings"
	"testing"
)

func testSources(m map[string]string) func(string) (SourceRow, bool) {
	return func(path string) (SourceRow, bool) {
		best := SourceRow{Source: "default"}
		for p, s := range m {
			if (p == path || strings.HasPrefix(path, p+"/")) && len(p) >= len(best.Path) {
				best = SourceRow{Path: p, Source: s}
			}
		}
		return best, true
	}
}

func find(n *Node, key string) *Node {
	if n.Key == key {
		return n
	}
	for _, c := range n.Children {
		if f := find(c, key); f != nil {
			return f
		}
	}
	return nil
}

func TestBuildTree(t *testing.T) {
	root, err := ParseSchema([]byte(dataSchema))
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"total","type":"real","nullable":true}]}],
	  "retries":2,"credentials":{"smtp":"SMTP_PASS"},"input":{"a":1}}`)
	tree := Build(root, cfg, testSources(map[string]string{"/retries": "agent", "/tables": "user"}), nil)

	if tree.Type != NGroup || tree.Label != "" {
		t.Fatalf("root = %+v", tree)
	}
	tables := find(tree, "config:/tables")
	if tables == nil || tables.Type != NList || tables.Label != "Tables" || len(tables.Children) != 1 {
		t.Fatalf("tables = %+v", tables)
	}
	if tables.Source != "user" || !tables.ShowSource || !tables.Pinned || tables.ResetPath != "/tables" {
		t.Fatalf("tables source = %+v", tables)
	}
	if tables.AddLabel != "Add table" {
		t.Fatalf("add label = %q", tables.AddLabel)
	}
	item := tables.Children[0]
	if item.Type != NItem || item.Summary != "orders" || item.Index != 0 {
		t.Fatalf("item = %+v", item)
	}
	name := find(tree, "config:/tables/0/name")
	if name == nil || name.Type != NScalar || name.Value != "orders" || !name.ShowSource || !name.Inherited || name.Source != "user" || name.Pinned {
		t.Fatalf("name = %+v", name)
	}
	col := find(tree, "config:/tables/0/columns/0/type")
	if col == nil || col.Field.Kind != Enum || col.Value != "real" {
		t.Fatalf("column type = %+v", col)
	}
	if nl := find(tree, "config:/tables/0/columns/0/nullable"); nl == nil || !nl.Checked {
		t.Fatalf("nullable = %+v", nl)
	}
	// An absent optional property still gets a control, empty, with its default.
	seed := find(tree, "config:/tables/0/seedHints")
	if seed == nil || seed.Value != "" {
		t.Fatalf("seedHints = %+v", seed)
	}
	retries := find(tree, "config:/retries")
	if retries.Value != "2" || retries.Source != "agent" || !retries.Pinned || retries.ResetPath != "/retries" {
		t.Fatalf("retries = %+v", retries)
	}
	if ratio := find(tree, "config:/ratio"); ratio.Value != "" || ratio.Source != "default" || ratio.Pinned || !ratio.ShowSource {
		t.Fatalf("ratio = %+v", ratio)
	}
	cred := find(tree, "config:/credentials")
	if cred.Type != NMap || len(cred.Children) != 1 || cred.Children[0].Label != "smtp" || cred.Children[0].Value != "SMTP_PASS" {
		t.Fatalf("credentials = %+v", cred)
	}
	if in := find(tree, "config:/input"); in.Type != NScalar || in.Value != `{"a":1}` {
		t.Fatalf("input = %+v", in)
	}
}

func TestBuildTreeDefaultsAndOverrides(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	tree := Build(root, raw(`{}`), testSources(nil), func(key string) (string, bool) {
		if key == "config:/retries" {
			return "typed", true
		}
		return "", false
	})
	if r := find(tree, "config:/retries"); r.Value != "typed" || r.Placeholder != "0" {
		t.Fatalf("retries = %+v", r)
	}
	if tb := find(tree, "config:/tables"); tb.Type != NList || len(tb.Children) != 0 {
		t.Fatalf("tables = %+v", tb)
	}
}

// Issue #95: the inspector showed a table's internal id as an editable
// field. The stable id of a list item is generated (Skeleton) and never a
// control, in the list or in the add form.
func TestListItemIDIsNotAControl(t *testing.T) {
	root, err := ParseSchema([]byte(dataSchema))
	if err != nil {
		t.Fatal(err)
	}
	cfg := raw(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"total","type":"real"}]}]}`)
	tree := Build(root, cfg, testSources(nil), nil)
	for _, key := range []string{"config:/tables/0/id", "config:/tables/0/columns/0/id"} {
		if n := find(tree, key); n != nil {
			t.Errorf("%s is a control: %+v", key, n)
		}
	}
	if find(tree, "config:/tables/0/name") == nil || find(tree, "config:/tables/0/columns/0/name") == nil {
		t.Fatal("the other fields of the item are gone")
	}
	item := prop(root, "tables").Items
	skeleton := Skeleton(item, func(string) string { return "i1" })
	if string(skeleton) != `{"id":"i1"}` {
		t.Fatalf("skeleton = %s", skeleton)
	}
	add := BuildWith(item, skeleton, Options{KeyPrefix: "add:/tables|"})
	if n := find(add, "add:/tables|/id"); n != nil {
		t.Fatalf("the add form has an id control: %+v", n)
	}
	if find(add, "add:/tables|/name") == nil {
		t.Fatal("the add form lost its name control")
	}
}

func TestSignatureIgnoresValuesAndSources(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	a := Build(root, raw(`{"retries":1,"tables":[{"id":"a","name":"x"}]}`), testSources(nil), nil)
	b := Build(root, raw(`{"retries":9,"tables":[{"id":"a","name":"y"}]}`), testSources(map[string]string{"/retries": "user"}), nil)
	if a.Signature() != b.Signature() {
		t.Fatal("values or sources changed the structure")
	}
	c := Build(root, raw(`{"tables":[{"id":"a","name":"x"},{"id":"b","name":"z"}]}`), testSources(nil), nil)
	if a.Signature() == c.Signature() {
		t.Fatal("a new list item did not change the structure")
	}
	d := Build(root, raw(`{"credentials":{"k":"v"}}`), testSources(nil), nil)
	e := Build(root, raw(`{}`), testSources(nil), nil)
	if d.Signature() == e.Signature() {
		t.Fatal("a new map entry did not change the structure")
	}
}

func TestBuildUnknownSources(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	tree := Build(root, raw(`{"retries":1}`), func(string) (SourceRow, bool) { return SourceRow{}, false }, nil)
	r := find(tree, "config:/retries")
	if !r.ShowSource || r.Source != "" || r.Pinned {
		t.Fatalf("retries = %+v", r)
	}
}

func TestScalarArray(t *testing.T) {
	root, _ := ParseSchema([]byte(`{"type":"object","properties":{"cols":{"type":"array","items":{"type":"string"}}}}`))
	tree := Build(root, raw(`{"cols":["a","b"]}`), testSources(nil), nil)
	l := find(tree, "config:/cols")
	if len(l.Children) != 2 || l.Children[1].Children[0].Value != "b" || l.Children[1].Summary != "b" {
		t.Fatalf("cols = %+v", l)
	}
	if l.AddLabel != "Add col" {
		t.Fatalf("add label = %q", l.AddLabel)
	}
}
