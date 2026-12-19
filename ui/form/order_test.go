package form

import "testing"

// The registry's schemas list properties alphabetically (Go map order), which
// puts "access" before "name". The form puts a name first, plain values next,
// the stable "id" after them and nested groups and lists last.
func prop(f *Field, key string) *Field {
	for _, p := range f.Props {
		if p.Key == key {
			return p
		}
	}
	return nil
}

func TestPropertyOrder(t *testing.T) {
	root, err := ParseSchema([]byte(`{"type":"object","properties":{
	 "access":{"type":"object","properties":{"read":{"type":"string"}}},
	 "columns":{"type":"array","items":{"type":"string"}},
	 "id":{"type":"string"},
	 "name":{"type":"string"},
	 "seedHints":{"type":"string"},
	 "ratio":{"type":"number"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, p := range root.Props {
		keys = append(keys, p.Key)
	}
	want := []string{"name", "seedHints", "ratio", "id", "access", "columns"}
	if len(keys) != len(want) {
		t.Fatalf("keys = %v", keys)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys = %v, want %v", keys, want)
		}
	}
}
