package form

import "testing"

// The edge inspector reads edges and their config from the snapshot (#112).
func TestParseModelReadsEdges(t *testing.T) {
	m, err := ParseModel([]byte(`{"revision":3,"nodes":[],"edges":[{"id":"e1","from":"a","fromPort":"data-api","to":"b","toPort":"data-api","config":{"mode":"read"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	e, ok := m.Edges["e1"]
	if !ok || e.From != "a" || e.To != "b" || e.FromPort != "data-api" || e.ToPort != "data-api" || string(e.Config) != `{"mode":"read"}` {
		t.Fatalf("edges %+v", m.Edges)
	}
}
