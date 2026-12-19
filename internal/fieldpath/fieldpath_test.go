package fieldpath

import (
	"encoding/json"
	"reflect"
	"testing"
)

func decode(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// An id segment never collides with a key or an index, whatever the key or
// id holds.
func TestM3IDSegmentsCannotCollideWithKeys(t *testing.T) {
	for _, id := range []string{"t1", "a/b", "~[x]", "]", "0"} {
		segs, err := Split(Item("/tables", id))
		if err != nil || len(segs) != 2 || !segs[1].IsID || segs[1].ID != id {
			t.Errorf("id %q: %+v %v", id, segs, err)
		}
	}
	for _, key := range []string{"~[t1]", "[t1]", "0", "~"} {
		segs, err := Split(Key("/m", key))
		if err != nil || len(segs) != 2 || segs[1].IsID || segs[1].Key != key {
			t.Errorf("key %q: %+v %v", key, segs, err)
		}
	}
}

func TestGetFollowsIDsKeysAndIndexes(t *testing.T) {
	v := decode(t, `{"tables":[{"id":"t1","columns":[{"id":"c/1","name":"a"}]}],"m":{"~[t1]":1},"list":[5,6]}`)
	for path, want := range map[string]any{
		"/tables/~[t1]/columns/~[c~11]/name": "a",
		"/m/~0[t1]":                          1.0,
		"/list/1":                            6.0,
		"":                                   v,
	} {
		if got, ok := Get(v, path); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("Get(%s) = %v, %v", path, got, ok)
		}
	}
	for _, path := range []string{"/tables/~[t2]", "/m/~[t1]", "/list/~[5]", "/list/01", "/tables/0x"} {
		if got, ok := Get(v, path); ok {
			t.Errorf("Get(%s) = %v, want nothing", path, got)
		}
	}
}

func TestM3DiffIsPerItemAndIgnoresOrder(t *testing.T) {
	old := decode(t, `[{"id":"a","name":"x","access":{"read":"public"}},{"id":"b","name":"y"}]`)
	cases := []struct {
		nw   string
		want []Leaf
	}{
		{`[{"id":"b","name":"y"},{"id":"a","name":"x","access":{"read":"public"}}]`, nil},
		{`[{"id":"a","name":"z","access":{"read":"public"}},{"id":"b","name":"y"}]`, []Leaf{{Path: "/t/~[a]/name"}}},
		{`[{"id":"a","name":"x","access":{}},{"id":"c","name":"w"}]`,
			[]Leaf{{Path: "/t/~[a]/access/read", Delete: true}, {Path: "/t/~[b]", Delete: true}, {Path: "/t/~[c]/id"}, {Path: "/t/~[c]/name"}}},
		// Without ids the array is one leaf.
		{`[{"name":"x"}]`, []Leaf{{Path: "/t"}}},
	}
	for _, c := range cases {
		if got := Diff("/t", old, true, decode(t, c.nw), true); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Diff to %s = %+v, want %+v", c.nw, got, c.want)
		}
	}
	// A present null is replaced whole, unlike an absent list (F1).
	if got := Diff("/t", nil, true, decode(t, `[{"id":"a"}]`), true); !reflect.DeepEqual(got, []Leaf{{Path: "/t"}}) {
		t.Errorf("over null = %+v", got)
	}
	if got := Diff("/t", nil, false, decode(t, `[{"id":"a"}]`), true); !reflect.DeepEqual(got, []Leaf{{Path: "/t/~[a]/id"}}) {
		t.Errorf("over nothing = %+v", got)
	}
	// Both empty: one leaf, as a plain array.
	if got := Diff("/t", nil, false, decode(t, `[]`), true); !reflect.DeepEqual(got, []Leaf{{Path: "/t"}}) {
		t.Errorf("empty = %+v", got)
	}
}

func TestReadableNamesItemsByName(t *testing.T) {
	cur := decode(t, `{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first"},{"id":"c2"}]}]}`)
	next := decode(t, `{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c9","name":"status"}]}]}`)
	for p, want := range map[string]string{
		"/tables/~[t1]/columns/~[c1]/name": "tables › orders › columns › first › name",
		"/tables/~[t1]/columns/~[c2]":      "tables › orders › columns › c2",
		"/tables/~[t1]/columns/~[c9]":      "tables › orders › columns › status",
		"/tables/~[t7]/name":               "tables › t7 › name",
	} {
		if got := Readable(p, " › ", cur, next); got != want {
			t.Errorf("Readable(%s) = %q, want %q", p, got, want)
		}
	}
}

func TestLabelShowsIDs(t *testing.T) {
	if got := Label("/tables/~[t-orders]/columns/~[c~1x]/name", " › "); got != "tables › t-orders › columns › c/x › name" {
		t.Errorf("label = %q", got)
	}
}
