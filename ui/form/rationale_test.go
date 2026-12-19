package form

import "testing"

// An LLM-set field shows why the model chose it (M3.3): the snapshot row's
// rationale reaches the form node next to the source chip.
func TestSourceRowRationaleReachesTheNode(t *testing.T) {
	m, err := ParseModel([]byte(`{"revision":3,"nodes":[{"id":"n1","kind":"logic","slug":"report","config":{"retries":1}}],
		"fieldSources":{"n1":[{"path":"/retries","source":"llm","rationale":"Fail fast."},{"path":"/timeoutSeconds","source":"user"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	row, ok := m.RowFor("n1", "/retries")
	if !ok || row.Source != "llm" || row.Rationale != "Fail fast." {
		t.Fatalf("row = %+v ok=%v", row, ok)
	}
	root, err := ParseSchema([]byte(`{"type":"object","properties":{"retries":{"type":"integer"},"timeoutSeconds":{"type":"integer"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	tree := Build(root, raw(`{"retries":1,"timeoutSeconds":30}`), func(path string) (SourceRow, bool) { return m.RowFor("n1", path) }, nil)
	retries, timeout := find(tree, "config:/retries"), find(tree, "config:/timeoutSeconds")
	if retries == nil || timeout == nil {
		keys := []string{}
		for _, c := range tree.Children {
			keys = append(keys, c.Key)
		}
		t.Fatalf("tree keys = %v", keys)
	}
	if retries.Source != "llm" || retries.Rationale != "Fail fast." {
		t.Errorf("retries = %q / %q", retries.Source, retries.Rationale)
	}
	if timeout.Source != "user" || timeout.Rationale != "" {
		t.Errorf("timeout = %q / %q", timeout.Source, timeout.Rationale)
	}
}
