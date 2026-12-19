package form

import "testing"

// Rule 4: an add form belongs to its parent's stable id, not to a position.
func TestAnchorFollowsTheParentWhenAnEarlierItemIsRemoved(t *testing.T) {
	before := raw(`{"tables":[{"id":"t1"},{"id":"t2","columns":[]}]}`)
	a := Anchor(before, "/tables/1/columns")
	if a != "/tables/#t2/columns" {
		t.Fatalf("anchor = %q", a)
	}
	after := raw(`{"tables":[{"id":"t2","columns":[]}]}`) // t1 was removed
	if p, ok := ResolveAnchor(after, a); !ok || p != "/tables/0/columns" {
		t.Fatalf("resolved = %q %v, want the list of t2 at its new position", p, ok)
	}
	// And the other way: an insert before it.
	inserted := raw(`{"tables":[{"id":"t0"},{"id":"t1"},{"id":"t2"}]}`)
	if p, ok := ResolveAnchor(inserted, a); !ok || p != "/tables/2/columns" {
		t.Fatalf("resolved = %q %v", p, ok)
	}
	// The parent is gone: the form has nowhere to go.
	if _, ok := ResolveAnchor(raw(`{"tables":[{"id":"t1"}]}`), a); ok {
		t.Fatal("an anchor to a removed parent resolved")
	}
	// A different parent with the same position is not the parent.
	other := raw(`{"tables":[{"id":"t1"},{"id":"t3"}]}`)
	if _, ok := ResolveAnchor(other, a); ok {
		t.Fatal("resolved to another item at the same position")
	}
	if Anchor(before, "/retries") != "/retries" || Anchor(raw(`{"xs":[{"n":1}]}`), "/xs/0/ys") != "/xs/0/ys" {
		t.Fatal("paths without ids stay as they are")
	}
}

// Rule 4: Save reads what is in the controls now. Invalid text is an error,
// not a fall back to an older valid value.
func TestCollectAddRejectsInvalidCurrentText(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	item := prop(root, "tables").Items
	name, seed := prop(item, "name"), prop(item, "seedHints")
	skeleton := raw(`{"id":"i1"}`)

	got, err := CollectAdd(item, skeleton, []AddField{{F: name, Path: "/name", Text: "orders"}, {F: seed, Path: "/seedHints", Text: ""}})
	if err != nil || string(got) != `{"id":"i1","name":"orders"}` {
		t.Fatalf("got %s %v", got, err)
	}
	// An integer field with text that is not a number: rejected.
	cols := &Field{Kind: Object, Props: []*Field{{Key: "n", Kind: Integer}}}
	_, err = CollectAdd(cols, raw(`{}`), []AddField{{F: cols.Props[0], Path: "/n", Text: "12x"}})
	fe, ok := err.(*FieldError)
	if !ok || fe.Path != "/n" || fe.Err == nil {
		t.Fatalf("err = %#v", err)
	}
	// A required field left empty is dropped here and caught by Missing.
	got, err = CollectAdd(item, skeleton, []AddField{{F: name, Path: "/name", Text: ""}})
	if err != nil || len(Missing(item, got)) != 1 {
		t.Fatalf("got %s %v", got, err)
	}
	// A scalar item.
	tag := &Field{Kind: String}
	if got, err := CollectAdd(tag, raw(`""`), []AddField{{F: tag, Path: "", Text: "x"}}); err != nil || string(got) != `"x"` {
		t.Fatalf("scalar: %s %v", got, err)
	}
}

// Rule 4: Cancel leaves no state of the form behind.
func TestDropPrefixClearsTheFormsState(t *testing.T) {
	m := map[string]string{
		"add:/tables/#t1/columns|/name": "x",
		"add:/tables/#t1/columns|/type": "real",
		"add:/tables/#t2/columns|/name": "keep",
		"config:/tables/0/name":         "keep",
	}
	DropPrefix(m, "add:/tables/#t1/columns|")
	if len(m) != 2 || m["add:/tables/#t2/columns|/name"] != "keep" || m["config:/tables/0/name"] != "keep" {
		t.Fatalf("m = %v", m)
	}
}
