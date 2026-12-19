package form

import (
	"reflect"
	"testing"
)

const dataSchema = `{
 "type":"object","additionalProperties":{"not":{}},
 "properties":{
  "tables":{"type":"array","default":[],"items":{"type":"object","required":["id","name"],
   "properties":{"id":{"type":"string","minLength":1},"name":{"type":"string","minLength":1},
    "columns":{"type":"array","items":{"type":"object","required":["id","name","type"],
      "properties":{"id":{"type":"string","minLength":1},"name":{"type":"string","minLength":1},
       "type":{"type":"string","enum":["text","integer","real"]},"nullable":{"type":"boolean","default":false},
       "default":{}}}},
    "seedHints":{"type":"string"}}}},
  "retries":{"type":"integer","minimum":0,"default":0},
  "ratio":{"type":"number","maximum":1.5},
  "credentials":{"type":"object","additionalProperties":{"type":"string","minLength":1}},
  "input":{"type":"object"}
 }}`

// The kinds registry describes the column ref field ("table.column, for
// example customers.id"); the description reaches the field, and its node, so
// the inspector shows it as a hint.
func TestParseSchemaKeepsTheDescription(t *testing.T) {
	root, err := ParseSchema([]byte(`{"type":"object","properties":{
	  "tables":{"type":"array","items":{"type":"object","properties":{
	    "id":{"type":"string"},
	    "columns":{"type":"array","items":{"type":"object","properties":{
	      "id":{"type":"string"},
	      "ref":{"type":"string","description":"table.column, for example customers.id"}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ref := prop(prop(prop(root, "tables").Items, "columns").Items, "ref")
	if ref.Description != "table.column, for example customers.id" {
		t.Fatalf("description = %q", ref.Description)
	}
	tree := Build(root, raw(`{"tables":[{"id":"t","columns":[{"id":"c","ref":"customers.id"}]}]}`), nil, nil)
	n := find(tree, "config:/tables/0/columns/0/ref")
	if n == nil || n.Field.Description != ref.Description {
		t.Fatalf("ref node = %+v", n)
	}
	if prop(root, "tables").Description != "" {
		t.Fatal("a field without a description got one")
	}
}

func TestParseSchemaKinds(t *testing.T) {
	root, err := ParseSchema([]byte(dataSchema))
	if err != nil {
		t.Fatal(err)
	}
	if root.Kind != Object {
		t.Fatalf("root kind = %v", root.Kind)
	}
	var keys []string
	for _, p := range root.Props {
		keys = append(keys, p.Key)
	}
	// Plain values first, then lists and maps (see TestPropertyOrder).
	if want := []string{"retries", "ratio", "input", "tables", "credentials"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
	tables := prop(root, "tables")
	if tables.Kind != Array || tables.Items.Kind != Object || tables.Path != "/tables" {
		t.Fatalf("tables = %+v", tables)
	}
	id := prop(tables.Items, "id")
	if id.Key != "id" || !id.Required || id.Kind != String || id.MinLen != 1 {
		t.Fatalf("id = %+v", id)
	}
	cols := prop(tables.Items, "columns")
	typ := prop(cols.Items, "type")
	if typ.Kind != Enum || !reflect.DeepEqual(typ.Options, []string{"text", "integer", "real"}) {
		t.Fatalf("type = %+v", typ)
	}
	if prop(cols.Items, "nullable").Kind != Boolean {
		t.Fatalf("nullable kind = %v", prop(cols.Items, "nullable").Kind)
	}
	if prop(cols.Items, "default").Kind != JSON {
		t.Fatalf("untyped default kind = %v", prop(cols.Items, "default").Kind)
	}
	if r := prop(root, "retries"); r.Kind != Integer || r.Min == nil || *r.Min != 0 || string(r.Default) != "0" {
		t.Fatalf("retries = %+v", r)
	}
	if r := prop(root, "ratio"); r.Kind != Number || r.Max == nil || *r.Max != 1.5 {
		t.Fatalf("ratio = %+v", r)
	}
	if c := prop(root, "credentials"); c.Kind != Map || c.Items.Kind != String {
		t.Fatalf("credentials = %+v", c)
	}
	if in := prop(root, "input"); in.Kind != JSON {
		t.Fatalf("free object kind = %v", in.Kind)
	}
}

func TestParseSchemaErrors(t *testing.T) {
	if _, err := ParseSchema([]byte(`[1]`)); err == nil {
		t.Fatal("array schema accepted")
	}
	if _, err := ParseSchema([]byte(`{`)); err == nil {
		t.Fatal("broken JSON accepted")
	}
}

func TestTitle(t *testing.T) {
	for in, want := range map[string]string{
		"timeoutSeconds": "Timeout seconds", "baseURL": "Base URL", "tables": "Tables",
		"profileFields": "Profile fields", "seedHints": "Seed hints", "": "",
	} {
		if got := Title(in); got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseKinds(t *testing.T) {
	body := `[{"id":"data","version":1,"schema":` + dataSchema + `},{"id":"x","version":2,"schema":{"type":"object"}}]`
	ks, err := ParseKinds([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if ks["data"] == nil || ks["data"].Kind != Object || ks["x"] == nil {
		t.Fatalf("kinds = %v", ks)
	}
	wrapped := `{"kinds":` + body + `}`
	if ks, err = ParseKinds([]byte(wrapped)); err != nil || len(ks) != 2 {
		t.Fatalf("wrapped: %v %v", ks, err)
	}
}
