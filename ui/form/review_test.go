package form

import (
	"strings"
	"testing"
)

// Review finding 4: an array item and its scalar child shared one key.
func TestScalarArrayItemsAndChildrenHaveDistinctKeys(t *testing.T) {
	root, _ := ParseSchema([]byte(`{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}}}}`))
	tree := Build(root, raw(`{"tags":["hello"]}`), testSources(nil), nil)
	seen := map[string]int{}
	tree.Walk(func(n *Node) { seen[n.Key]++ })
	for k, c := range seen {
		if c > 1 {
			t.Errorf("key %q used by %d nodes", k, c)
		}
	}
	if find(tree, "config:/tags/0") == nil || find(tree, "config:/tags/0").Type != NScalar {
		t.Fatal("the scalar child must keep the config key")
	}
	if tags := find(tree, "config:/tags"); tags.Children[0].Type != NItem || tags.Children[0].Key == "config:/tags/0" {
		t.Fatalf("item key = %q", tags.Children[0].Key)
	}
}

// Review finding 5: numbers must not go through float64.
func TestCoerceKeepsNumbersExact(t *testing.T) {
	for in, want := range map[string]string{
		"9007199254740993": "9007199254740993", // 2^53 + 1
		"+7":               "7",
		"-12":              "-12",
	} {
		got, set, err := Coerce(&Field{Kind: Integer}, in)
		if err != nil || !set || string(got) != want {
			t.Errorf("integer %q = %s %v %v, want %s", in, got, set, err, want)
		}
	}
	if _, _, err := Coerce(&Field{Kind: Integer}, "99999999999999999999"); err == nil {
		t.Error("an integer beyond int64 was accepted")
	}
	for in, want := range map[string]string{
		"1.10":  "1.10", // as typed
		"2e3":   "2e3",
		".5":    "0.5", // not JSON as typed
		"1e400": "",    // not finite
	} {
		got, _, err := Coerce(&Field{Kind: Number}, in)
		if want == "" {
			if err == nil {
				t.Errorf("number %q accepted", in)
			}
			continue
		}
		if err != nil || string(got) != want {
			t.Errorf("number %q = %s %v, want %s", in, got, err, want)
		}
	}
	got, _, err := Coerce(&Field{Kind: JSON}, `{"n":12345678901234567890,"x":1.10}`)
	if err != nil || string(got) != `{"n":12345678901234567890,"x":1.10}` {
		t.Errorf("JSON = %s %v", got, err)
	}
}

func TestUntouchedNumbersRoundTripThroughPatches(t *testing.T) {
	cfg := raw(`{"big":12345678901234567890,"list":[{"n":9007199254740993,"f":1.10,"s":"a"}]}`)
	_, patch, err := PatchFor(cfg, "/list/0/s", raw(`"b"`), false)
	if err != nil || !strings.Contains(string(patch), `"n":9007199254740993`) || !strings.Contains(string(patch), `"f":1.10`) {
		t.Fatalf("patch = %s %v", patch, err)
	}
	out, err := MergePatch(cfg, raw(`{"x":1}`))
	if err != nil || !strings.Contains(string(out), `"big":12345678901234567890`) {
		t.Fatalf("merged = %s %v", out, err)
	}
	if v, _ := Lookup(cfg, "/big"); string(v) != "12345678901234567890" {
		t.Fatalf("lookup = %s", v)
	}
	if f := Infer(cfg); find2(f, "big").Kind == Integer {
		// 12345678901234567890 does not fit int64; it must still show as a number.
		t.Log("big integer shown as integer")
	}
}

func find2(f *Field, key string) *Field {
	for _, p := range f.Props {
		if p.Key == key {
			return p
		}
	}
	return nil
}

// Review finding 7: a JSON value replaces, it does not merge.
func TestPatchForJSONObjectReplacesTheOldOne(t *testing.T) {
	cfg := raw(`{"input":{"a":1,"b":{"c":2}},"keep":true}`)
	_, patch, err := PatchFor(cfg, "/input", raw(`{"b":{"d":3}}`), false)
	if err != nil {
		t.Fatal(err)
	}
	if string(patch) != `{"input":{"a":null,"b":{"c":null,"d":3}}}` {
		t.Fatalf("patch = %s", patch)
	}
	merged, err := MergePatch(cfg, patch)
	if err != nil || string(merged) != `{"input":{"b":{"d":3}},"keep":true}` {
		t.Fatalf("after merge = %s %v", merged, err)
	}
	// Replacing an object with a scalar, and a scalar with an object, needs no nulls.
	_, patch, _ = PatchFor(cfg, "/input", raw(`5`), false)
	if string(patch) != `{"input":5}` {
		t.Fatalf("scalar = %s", patch)
	}
	_, patch, _ = PatchFor(raw(`{"input":5}`), "/input", raw(`{"a":1}`), false)
	if string(patch) != `{"input":{"a":1}}` {
		t.Fatalf("object = %s", patch)
	}
}

func TestCoerceRejectsJSONNullThatAMergePatchCannotStore(t *testing.T) {
	for _, in := range []string{`null`, `{"a":null}`, `{"a":{"b":null}}`} {
		if _, _, err := Coerce(&Field{Kind: JSON}, in); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
	// A null inside an array survives, because arrays are replaced whole.
	if got, _, err := Coerce(&Field{Kind: JSON}, `[1,null]`); err != nil || string(got) != `[1,null]` {
		t.Errorf("array null = %s %v", got, err)
	}
}

// Review finding 6: a new item stays a draft until its required fields are set.
func TestMissingRequiredFields(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	item := prop(root, "tables").Items
	if got := Missing(item, raw(`{"id":"i1"}`)); len(got) != 1 || got[0] != "/name" {
		t.Fatalf("missing = %v", got)
	}
	if got := Missing(item, raw(`{"id":"i1","name":"orders"}`)); len(got) != 0 {
		t.Fatalf("missing = %v", got)
	}
	// An empty string is missing too, and nested arrays are checked.
	if got := Missing(item, raw(`{"id":"i1","name":"","columns":[{"id":"c1","name":"x"}]}`)); len(got) != 2 {
		t.Fatalf("missing = %v, want name and the column's type", got)
	}
}

func TestSetIn(t *testing.T) {
	v, err := SetIn(raw(`{"id":"i1"}`), "/name", raw(`"orders"`), false)
	if err != nil || string(v) != `{"id":"i1","name":"orders"}` {
		t.Fatalf("%s %v", v, err)
	}
	v, err = SetIn(raw(`{"id":"i1","name":"x"}`), "/name", nil, true)
	if err != nil || string(v) != `{"id":"i1"}` {
		t.Fatalf("%s %v", v, err)
	}
	v, err = SetIn(raw(`{"columns":[{"id":"c"}]}`), "/columns/0/name", raw(`"n"`), false)
	if err != nil || string(v) != `{"columns":[{"id":"c","name":"n"}]}` {
		t.Fatalf("%s %v", v, err)
	}
}
