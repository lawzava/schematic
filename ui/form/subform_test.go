package form

import "testing"

// Fields inside list items show the source of the list's own row, marked as
// inherited and without a reset of their own (U8).
func TestFieldsInArrayItemsInheritTheListsSource(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	cfg := raw(`{"tables":[{"id":"t1","name":"a","columns":[{"id":"c1","name":"total","type":"real"}]}],"retries":1}`)
	tree := Build(root, cfg, testSources(map[string]string{"/tables": "agent"}), nil)
	col := find(tree, "config:/tables/0/columns/0/name")
	if col == nil || !col.ShowSource || !col.Inherited || col.Source != "agent" || col.Pinned || col.ResetPath != "" {
		t.Fatalf("column name = %+v", col)
	}
	// A top-level field has its own source and is not inherited.
	if r := find(tree, "config:/retries"); r.Inherited {
		t.Fatalf("retries = %+v", r)
	}
	// With no sources reported the chip stays "unknown", still inherited.
	tree = Build(root, cfg, func(string) (SourceRow, bool) { return SourceRow{}, false }, nil)
	if c := find(tree, "config:/tables/0/name"); !c.ShowSource || c.Source != "" || !c.Inherited {
		t.Fatalf("unknown = %+v", c)
	}
}

// The inline add form is its own tree: its keys carry a prefix, so no config
// path, whatever its characters, can collide with them (a config key may
// start with "@" or contain "|").
func TestSubFormKeysDoNotCollideWithConfigKeys(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	item := prop(root, "tables").Items
	sub := BuildWith(item, raw(`{"id":"i1"}`), Options{KeyPrefix: "add:config:/tables|"})
	seen := map[string]bool{}
	sub.Walk(func(n *Node) {
		if n.Key == "" {
			return
		}
		if len(n.Key) < 19 || n.Key[:19] != "add:config:/tables|" {
			t.Errorf("key %q lacks the prefix", n.Key)
		}
		seen[n.Key] = true
	})
	if !seen["add:config:/tables|/name"] {
		t.Fatalf("keys = %v", seen)
	}
	// Free-form keys beginning with "@" stay ordinary config keys.
	free, _ := ParseSchema([]byte(`{"type":"object","properties":{"credentials":{"type":"object","additionalProperties":{"type":"string"}}}}`))
	tree := Build(free, raw(`{"credentials":{"@x":"v","a|b":"w"}}`), testSources(nil), nil)
	for _, k := range []string{"config:/credentials/@x", "config:/credentials/a|b"} {
		if find(tree, k) == nil {
			t.Errorf("no node %q", k)
		}
	}
}

func TestSubFormScalarItemHasAPathOfItsOwn(t *testing.T) {
	f := &Field{Kind: String, Title: "Column"}
	sub := BuildWith(f, raw(`"a"`), Options{KeyPrefix: "add:k|"})
	var leaf *Node
	sub.Walk(func(n *Node) {
		if n.Type == NScalar {
			leaf = n
		}
	})
	if leaf == nil || leaf.Path != "" || leaf.Value != "a" {
		t.Fatalf("leaf = %+v", leaf)
	}
}
