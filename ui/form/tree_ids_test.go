package form

import "testing"

// M3: provenance inside id-keyed lists is per field, by item id. A column
// field's chip shows the row at its own id path: the person's rename shows
// user, the LLM's new column llm. Fields in list items still offer no reset
// and no rationale line (ChipOnly).
func TestM3ColumnFieldChipShowsItsOwnSource(t *testing.T) {
	root, _ := ParseSchema([]byte(dataSchema))
	cfg := raw(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name","type":"text"},{"id":"c3","name":"created_at","type":"text"}]}]}`)
	m, err := ParseModel([]byte(`{"nodes":[{"id":"A","config":{}}],"fieldSources":{"A":[
		{"path":"/tables/~[t1]/name","source":"llm"},
		{"path":"/tables/~[t1]/columns/~[c1]/name","source":"user"},
		{"path":"/tables/~[t1]/columns/~[c1]/type","source":"llm"},
		{"path":"/tables/~[t1]/columns/~[c3]/name","source":"llm"},
		{"path":"/tables/~[t1]/columns/~[c3]/type","source":"llm"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	tree := Build(root, cfg, func(p string) (SourceRow, bool) { return m.RowFor("A", p) }, nil)
	for key, want := range map[string]string{
		"config:/tables/0/columns/0/name": "user",
		"config:/tables/0/columns/0/type": "llm",
		"config:/tables/0/columns/1/name": "llm",
		"config:/tables/0/name":           "llm",
		"config:/tables":                  "mixed",
		"config:/tables/0/columns":        "mixed",
	} {
		n := find(tree, key)
		if n == nil || n.Source != want || n.Pinned || n.ResetPath != "" {
			t.Errorf("%s = %+v, want source %s without reset", key, n, want)
			continue
		}
		if n.Type == NScalar && (!n.ChipOnly || n.Inherited) {
			t.Errorf("%s: a field with its own row is not inherited, and stays chip-only in a list: %+v", key, n)
		}
	}
	// A list without ids keeps the index path, and its fields inherit the
	// list's row as before.
	plain := Build(root, raw(`{"tables":[{"name":"x"}]}`), testSources(map[string]string{"/tables": "user"}), nil)
	if n := find(plain, "config:/tables/0/name"); n == nil || !n.Inherited || n.Source != "user" {
		t.Fatalf("plain list field = %+v", n)
	}
}
