package form

import "testing"

const snapBody = `{"project":"P","name":"n","revision":7,"seq":19,
 "nodes":[
  {"id":"A","kind":"data","kindVersion":1,"slug":"db","displayName":"Database","intent":"store things","config":{"tables":[]}},
  {"id":"B","parent":"A","kind":"step.code","slug":"c","displayName":"","intent":"","config":{}}],
 "edges":[],"layout":[],"ink":[],
 "notes":{"A":[{"id":"N1","node":"A","actor":{"type":"user","session":"s1"},"body":"hello","createdAt":"2026-01-02T03:04:05Z","resolved":false},
               {"id":"N2","node":"A","actor":{"type":"agent","id":"claude","session":"mcp:x"},"body":"done","createdAt":"2026-01-02T03:05:05Z","resolved":true}]},
 "fieldSources":{"A":[{"path":"/tables","source":"user"},{"path":"/retries","source":"agent"}]}}`

func TestParseModel(t *testing.T) {
	m, err := ParseModel([]byte(snapBody))
	if err != nil {
		t.Fatal(err)
	}
	if m.Revision != 7 || m.Seq != 19 {
		t.Fatalf("rev/seq = %d/%d", m.Revision, m.Seq)
	}
	a, ok := m.Nodes["A"]
	if !ok || a.Slug != "db" || a.DisplayName != "Database" || a.Intent != "store things" || a.KindVersion != 1 || string(a.Config) != `{"tables":[]}` {
		t.Fatalf("node A = %+v", a)
	}
	if len(m.Notes["A"]) != 2 || m.Notes["A"][1].Actor.Type != "agent" || !m.Notes["A"][1].Resolved {
		t.Fatalf("notes = %+v", m.Notes["A"])
	}
	if !m.SourcesKnown {
		t.Fatal("sources should be known")
	}
}

func TestSourceOf(t *testing.T) {
	m, _ := ParseModel([]byte(snapBody))
	for _, c := range []struct {
		owner, path, want string
		ok                bool
	}{
		{"A", "/tables", "user", true},
		{"A", "/tables/0/name", "user", true}, // nearest ancestor row
		{"A", "/retries", "agent", true},
		{"A", "/other", "default", true},
		{"B", "/x", "default", true},
	} {
		got, ok := m.SourceOf(c.owner, c.path)
		if got != c.want || ok != c.ok {
			t.Errorf("SourceOf(%s,%s) = %q,%v want %q,%v", c.owner, c.path, got, ok, c.want, c.ok)
		}
	}
	// A server without field sources: the source is unknown, never "default".
	m2, _ := ParseModel([]byte(`{"revision":1,"seq":1,"nodes":[{"id":"A","kind":"data","config":{}}]}`))
	if m2.SourcesKnown {
		t.Fatal("sources reported known")
	}
	if got, ok := m2.SourceOf("A", "/x"); ok || got != "" {
		t.Fatalf("unknown = %q,%v", got, ok)
	}
}

func TestParseModelBad(t *testing.T) {
	if _, err := ParseModel([]byte(`nope`)); err == nil {
		t.Fatal("accepted")
	}
}

func TestPinned(t *testing.T) {
	for src, pinned := range map[string]bool{"default": false, "llm": false, "user": true, "agent": true} {
		if got := Pinned(src); got != pinned {
			t.Errorf("Pinned(%s) = %v", src, got)
		}
	}
}

// Issue #108: the model records sources on leaves, so a JSON-kind field such as
// a frontend's Source has rows only below its own path. Its chip is the source
// all those rows share, or "mixed" when they differ; never "default".
func TestRowForDescendants(t *testing.T) {
	m, err := ParseModel([]byte(`{"revision":1,"seq":1,"nodes":[],"fieldSources":{
	 "F":[{"path":"/source/type","source":"user"},{"path":"/source/upload","source":"user"}],
	 "L":[{"path":"/source/type","source":"llm","rationale":"why"},{"path":"/source/upload","source":"llm","rationale":"why"}],
	 "M":[{"path":"/source/type","source":"user"},{"path":"/source/upload","source":"llm"}],
	 "P":[{"path":"/sourceMap","source":"user"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		owner, path, want, rationale string
	}{
		{"F", "/source", "user", ""},
		{"L", "/source", "llm", "why"},
		{"M", "/source", "mixed", ""},
		{"P", "/source", "default", ""}, // a sibling with a common prefix is no descendant
		{"F", "/source/type", "user", ""},
	} {
		row, ok := m.RowFor(c.owner, c.path)
		if !ok || row.Source != c.want || row.Rationale != c.rationale {
			t.Errorf("RowFor(%s,%s) = %+v,%v want %q", c.owner, c.path, row, ok, c.want)
		}
		// Only a row at the path or an ancestor can be reset there.
		if c.path == "/source" && (row.Path != "" || !row.Derived == (c.want != "default")) {
			t.Errorf("RowFor(%s,%s) = %+v: a descendant chip must be derived with no reset path", c.owner, c.path, row)
		}
	}
}

// A chip taken from descendant rows offers no reset: field.reset needs a row
// at the field's own path.
func TestDerivedChipHasNoReset(t *testing.T) {
	root, err := ParseSchema([]byte(`{"type":"object","properties":{"source":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := ParseModel([]byte(`{"revision":1,"seq":1,"nodes":[],"fieldSources":{"F":[{"path":"/source/type","source":"user"}]}}`))
	tree := Build(root, raw(`{"source":{"type":"zip"}}`), func(p string) (SourceRow, bool) { return m.RowFor("F", p) }, nil)
	src := find(tree, "config:/source")
	if src == nil || src.Field.Kind != JSON || !src.ShowSource || src.Source != "user" || src.Pinned || src.ResetPath != "" {
		t.Fatalf("source = %+v", src)
	}
}
