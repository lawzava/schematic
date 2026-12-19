package form

import (
	"encoding/json"
	"testing"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestTokens(t *testing.T) {
	got := Tokens("/a/b~1c/d~0e")
	want := []string{"a", "b/c", "d~e"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("Tokens = %q", got)
	}
	if len(Tokens("")) != 0 {
		t.Fatal("empty pointer has tokens")
	}
	if Join("/a", "b/c") != "/a/b~1c" || Join("", "x") != "/x" {
		t.Fatal("Join")
	}
}

func TestLookup(t *testing.T) {
	cfg := raw(`{"a":{"b":[{"c":1},{"c":2}]},"s":"x"}`)
	v, ok := Lookup(cfg, "/a/b/1/c")
	if !ok || string(v) != "2" {
		t.Fatalf("got %s %v", v, ok)
	}
	if _, ok := Lookup(cfg, "/a/zzz"); ok {
		t.Fatal("missing found")
	}
	if _, ok := Lookup(cfg, "/a/b/9"); ok {
		t.Fatal("out of range found")
	}
	if v, _ := Lookup(cfg, ""); string(v) != string(cfg) {
		t.Fatalf("root = %s", v)
	}
}

func TestCoerce(t *testing.T) {
	min := 1.0
	max := 10.0
	cases := []struct {
		f    Field
		in   string
		want string
		set  bool
		bad  bool
	}{
		{Field{Kind: String}, "hi", `"hi"`, true, false},
		{Field{Kind: String}, "", "", false, false},
		{Field{Kind: String, Required: true}, "", "", false, true},
		{Field{Kind: String, MinLen: 3}, "ab", "", false, true},
		{Field{Kind: Integer}, " 42 ", "42", true, false},
		{Field{Kind: Integer}, "4.5", "", false, true},
		{Field{Kind: Integer, Min: &min}, "0", "", false, true},
		{Field{Kind: Number, Max: &max}, "11", "", false, true},
		{Field{Kind: Number}, "2.5", "2.5", true, false},
		{Field{Kind: Number}, "abc", "", false, true},
		{Field{Kind: Enum, Options: []string{"a", "b"}}, "b", `"b"`, true, false},
		{Field{Kind: Enum, Options: []string{"a", "b"}}, "c", "", false, true},
		{Field{Kind: Enum, Options: []string{"a"}}, "", "", false, false},
		{Field{Kind: JSON}, `{"k":[1]}`, `{"k":[1]}`, true, false},
		{Field{Kind: JSON}, `{`, "", false, true},
		{Field{Kind: JSON}, "", "", false, false},
	}
	for i, c := range cases {
		got, set, err := Coerce(&c.f, c.in)
		if (err != nil) != c.bad {
			t.Errorf("%d: err = %v, want bad=%v", i, err, c.bad)
			continue
		}
		if err == nil && (set != c.set || string(got) != c.want) {
			t.Errorf("%d: got %s set=%v, want %s set=%v", i, got, set, c.want, c.set)
		}
	}
}

func TestPatchForPlain(t *testing.T) {
	cfg := raw(`{"a":1}`)
	p, patch, err := PatchFor(cfg, "/db/engine", raw(`"x"`), false)
	if err != nil || p != "/db/engine" || string(patch) != `{"db":{"engine":"x"}}` {
		t.Fatalf("%q %s %v", p, patch, err)
	}
	p, patch, err = PatchFor(cfg, "/a", nil, true)
	if err != nil || p != "/a" || string(patch) != `{"a":null}` {
		t.Fatalf("remove: %q %s %v", p, patch, err)
	}
}

func TestPatchForArrayReplacesWholeArray(t *testing.T) {
	cfg := raw(`{"tables":[{"id":"t1","name":"a","columns":[{"id":"c1","name":"x"}]},{"id":"t2","name":"b"}],"retries":1}`)
	p, patch, err := PatchFor(cfg, "/tables/0/columns/0/name", raw(`"y"`), false)
	if err != nil || p != "/tables" {
		t.Fatalf("%q %v", p, err)
	}
	want := `{"tables":[{"columns":[{"id":"c1","name":"y"}],"id":"t1","name":"a"},{"id":"t2","name":"b"}]}`
	if string(patch) != want {
		t.Fatalf("patch = %s\nwant    %s", patch, want)
	}
	// Removing an optional key inside an item.
	_, patch, err = PatchFor(cfg, "/tables/1/name", nil, true)
	if err != nil || string(patch) != `{"tables":[{"columns":[{"id":"c1","name":"x"}],"id":"t1","name":"a"},{"id":"t2"}]}` {
		t.Fatalf("%s %v", patch, err)
	}
	if _, _, err = PatchFor(cfg, "/tables/7/name", raw(`"z"`), false); err == nil {
		t.Fatal("index out of range accepted")
	}
}

func TestArrayEdits(t *testing.T) {
	cfg := raw(`{"roles":[{"id":"r1","name":"a"},{"id":"r2","name":"b"}]}`)
	p, patch, err := ArrayAppend(cfg, "/roles", raw(`{"id":"r3","name":"c"}`))
	if err != nil || p != "/roles" || string(patch) != `{"roles":[{"id":"r1","name":"a"},{"id":"r2","name":"b"},{"id":"r3","name":"c"}]}` {
		t.Fatalf("append: %q %s %v", p, patch, err)
	}
	_, patch, err = ArrayRemove(cfg, "/roles", 0)
	if err != nil || string(patch) != `{"roles":[{"id":"r2","name":"b"}]}` {
		t.Fatalf("remove: %s %v", patch, err)
	}
	// Appending to an array that does not exist yet creates it.
	_, patch, err = ArrayAppend(raw(`{}`), "/roles", raw(`"x"`))
	if err != nil || string(patch) != `{"roles":["x"]}` {
		t.Fatalf("create: %s %v", patch, err)
	}
	// Nested: a new column inside tables[0].
	cfg = raw(`{"tables":[{"id":"t1","name":"a"}]}`)
	p, patch, err = ArrayAppend(cfg, "/tables/0/columns", raw(`{"id":"c1"}`))
	if err != nil || p != "/tables" || string(patch) != `{"tables":[{"columns":[{"id":"c1"}],"id":"t1","name":"a"}]}` {
		t.Fatalf("nested: %q %s %v", p, patch, err)
	}
	if _, _, err = ArrayRemove(cfg, "/tables", 3); err == nil {
		t.Fatal("remove out of range accepted")
	}
}

func TestSkeleton(t *testing.T) {
	root, err := ParseSchema([]byte(dataSchema))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	id := func(prefix string) string { n++; return prefix + string(rune('0'+n)) }
	// Only a string "id" property gets a generated stable ID; the user types the rest.
	got := Skeleton(prop(root, "tables").Items, id)
	if string(got) != `{"id":"i1"}` {
		t.Fatalf("skeleton = %s", got)
	}
	if string(Skeleton(&Field{Kind: String}, id)) != `""` {
		t.Fatal("string item skeleton")
	}
}

// Issue #102: a column from the add form starts nullable, so a plain add
// plans as add_column. A required column without a default would rebuild
// the table, or cannot be added at all to a table with rows.
func TestSkeletonStartsANewColumnNullable(t *testing.T) {
	root, err := ParseSchema([]byte(dataSchema))
	if err != nil {
		t.Fatal(err)
	}
	item := prop(prop(root, "tables").Items, "columns").Items
	skeleton := Skeleton(item, func(string) string { return "c1" })
	if string(skeleton) != `{"id":"c1","nullable":true}` {
		t.Fatalf("skeleton = %s", skeleton)
	}
	add := BuildWith(item, skeleton, Options{KeyPrefix: "add:/tables/#t1/columns|"})
	box := find(add, "add:/tables/#t1/columns|/nullable")
	if box == nil || !box.Checked {
		t.Fatalf("nullable control = %+v, want checked", box)
	}
	// What the controls hold on save wins: an unchecked box stays false.
	got, err := CollectAdd(item, skeleton, []AddField{
		{F: prop(item, "name"), Path: "/name", Text: "status"},
		{F: prop(item, "type"), Path: "/type", Text: "text"},
		{F: prop(item, "nullable"), Path: "/nullable", Text: "true"},
	})
	if err != nil || string(got) != `{"id":"c1","name":"status","nullable":true,"type":"text"}` {
		t.Fatalf("got %s %v", got, err)
	}
	got, err = CollectAdd(item, skeleton, []AddField{{F: prop(item, "nullable"), Path: "/nullable", Text: "false"}})
	if err != nil || string(got) != `{"id":"c1","nullable":false}` {
		t.Fatalf("unchecked: %s %v", got, err)
	}
}

func TestEditableText(t *testing.T) {
	cases := []struct {
		f    Field
		raw  string
		want string
	}{
		{Field{Kind: String}, `"a b"`, "a b"},
		{Field{Kind: Integer}, `3`, "3"},
		{Field{Kind: Enum}, `"x"`, "x"},
		{Field{Kind: JSON}, `{"a":1}`, `{"a":1}`},
		{Field{Kind: String}, ``, ""},
		{Field{Kind: String}, `null`, ""},
	}
	for i, c := range cases {
		if got := Text(&c.f, raw(c.raw)); got != c.want {
			t.Errorf("%d: %q want %q", i, got, c.want)
		}
	}
}
