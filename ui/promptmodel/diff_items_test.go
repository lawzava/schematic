package promptmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

// M3 review: a proposal that adds or removes a whole item of an id-keyed list
// reads as a sentence with the item's name and type, never its id or JSON.
func TestM3WholeItemChangesReadAsSentences(t *testing.T) {
	col := json.RawMessage(`{"id":"c-orders-status","name":"status","nullable":false,"primary":false,"type":"text","unique":false}`)
	cases := []struct {
		f          Field
		name, line string
	}{
		{Field{Block: "store", Path: "/tables/~[t-orders]/columns/~[c-orders-status]", Label: "tables › orders › columns › status", Proposed: col},
			"store: orders", "add column status (text)"},
		{Field{Block: "store", Path: "/tables/~[t-orders]/columns/~[c-orders-status]", Label: "tables › orders › columns › status", Current: col, Proposed: json.RawMessage(`null`)},
			"store: orders", "remove column status"},
		{Field{Block: "store", Path: "/tables/~[t-inv]", Label: "tables › invoices", Proposed: json.RawMessage(`{"id":"t-inv","name":"invoices","columns":[]}`)},
			"store", "add table invoices"},
		{Field{Block: "users", Path: "/profileFields/~[p1]", Label: "profileFields › nickname", Current: json.RawMessage(`{"id":"p1","name":"nickname","type":"text"}`), Proposed: json.RawMessage(`null`)},
			"users", "remove profile field nickname"},
		{Field{Block: "store", Path: "/tables/~[t1]/indexes/~[i1]", Label: "tables › t1 › indexes › i1", Proposed: json.RawMessage(`{"id":"i1","columns":["a"]}`)},
			"store", "add index"},
		// No label (an older server): the list's owner is the block.
		{Field{Block: "store", Path: "/tables/~[t-orders]/columns/~[c-x]", Proposed: json.RawMessage(`{"id":"c-x","name":"x","type":"integer"}`)},
			"store", "add column x (integer)"},
	}
	for _, c := range cases {
		d := c.f.Diff(8)
		if len(d) != 1 || d[0].Name != c.name || d[0].Change != c.line {
			t.Errorf("%s: %+v, want %q %q", c.f.Path, d, c.name, c.line)
		}
		for _, l := range d {
			if s := l.Name + l.Change; strings.ContainsAny(s, "{}\"") || strings.Contains(s, "c-orders") || strings.Contains(s, "~[") {
				t.Errorf("%s shows an id or JSON: %q", c.f.Path, s)
			}
		}
	}
	// A field inside an item is still a value change.
	f := Field{Block: "store", Path: "/tables/~[t1]/columns/~[c1]/name", Label: "tables › orders › columns › first › name", Current: json.RawMessage(`"first"`), Proposed: json.RawMessage(`"given"`)}
	if d := f.Diff(8); len(d) != 1 || d[0].Change != `"first" → "given"` {
		t.Errorf("field change = %+v", d)
	}
}
