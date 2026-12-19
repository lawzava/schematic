package form

import "testing"

func TestMergePatch(t *testing.T) {
	cases := []struct{ cfg, patch, want string }{
		{`{"a":1,"b":{"c":2}}`, `{"b":{"d":3}}`, `{"a":1,"b":{"c":2,"d":3}}`},
		{`{"a":1,"b":{"c":2}}`, `{"a":null}`, `{"b":{"c":2}}`},
		{`{"a":[1,2]}`, `{"a":[3]}`, `{"a":[3]}`},
		{`{}`, `{"x":{"y":null}}`, `{"x":{}}`},
		{`{"a":{"b":1}}`, `{"a":5}`, `{"a":5}`},
		{``, `{"a":1}`, `{"a":1}`},
	}
	for i, c := range cases {
		got, err := MergePatch(raw(c.cfg), raw(c.patch))
		if err != nil || string(got) != c.want {
			t.Errorf("%d: got %s (%v), want %s", i, got, err, c.want)
		}
	}
	if _, err := MergePatch(raw(`{`), raw(`{}`)); err == nil {
		t.Error("broken config accepted")
	}
}

func TestInfer(t *testing.T) {
	f := Infer(raw(`{"name":"x","n":3,"r":1.5,"on":true,"list":[{"a":"b"}],"tags":["x"],"o":{"k":"v"},"z":null}`))
	if f.Kind != Object {
		t.Fatalf("root = %v", f.Kind)
	}
	kinds := map[string]Kind{}
	for _, p := range f.Props {
		kinds[p.Key] = p.Kind
		if p.Path != "/"+p.Key {
			t.Errorf("path of %s = %s", p.Key, p.Path)
		}
	}
	want := map[string]Kind{"name": String, "n": Integer, "r": Number, "on": Boolean, "list": Array, "tags": Array, "o": Object, "z": JSON}
	for k, w := range want {
		if kinds[k] != w {
			t.Errorf("%s = %v, want %v", k, kinds[k], w)
		}
	}
	// Properties come out in a stable (sorted) order.
	if f.Props[0].Key != "list" {
		t.Errorf("first = %s", f.Props[0].Key)
	}
	for _, p := range f.Props {
		if p.Key == "list" && (p.Items.Kind != Object || p.Items.Props[0].Key != "a") {
			t.Errorf("list items = %+v", p.Items)
		}
	}
	if Infer(raw(`[1]`)).Kind != Object || Infer(nil).Kind != Object {
		t.Error("non-object config should give an empty object form")
	}
}

func TestRowFor(t *testing.T) {
	m, _ := ParseModel([]byte(snapBody))
	row, known := m.RowFor("A", "/tables/0/name")
	if !known || row.Path != "/tables" || row.Source != "user" {
		t.Fatalf("row = %+v %v", row, known)
	}
	row, known = m.RowFor("A", "/zzz")
	if !known || row.Source != "default" || row.Path != "" {
		t.Fatalf("default row = %+v %v", row, known)
	}
}
