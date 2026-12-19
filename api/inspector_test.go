package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

func TestKindsEndpoint(t *testing.T) {
	e := newEnv(t)
	h := New(Config{Model: e.store, Live: e.live, Registry: kinds.New()})
	rec := do(h, "GET", "/api/kinds", nil)
	if rec.Code != 200 {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	var body struct {
		Kinds       []kinds.SchemaExport `json:"kinds"`
		EdgeSchemas []kinds.SchemaExport `json:"edgeSchemas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	var data *kinds.SchemaExport
	for i := range body.Kinds {
		if body.Kinds[i].ID == "data" {
			data = &body.Kinds[i]
		}
	}
	if data == nil || data.Version != 1 {
		t.Fatalf("kinds = %+v", body.Kinds)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(data.Schema, &schema); err != nil || schema.Properties["tables"] == nil {
		t.Fatalf("data schema = %s (%v)", data.Schema, err)
	}
	if len(body.EdgeSchemas) == 0 {
		t.Fatal("no edge schemas")
	}
}

func TestKindsEndpointNeedsRegistry(t *testing.T) {
	e := newEnv(t)
	h := New(Config{Model: e.store, Live: e.live})
	if rec := do(h, "GET", "/api/kinds", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 without a registry", rec.Code)
	}
}

type sourceRow struct {
	Path   string `json:"path"`
	Source string `json:"source"`
}

func TestSnapshotFieldSources(t *testing.T) {
	e := newEnv(t)
	cfg := json.RawMessage(`{"retries":1,"nested":{"x":2}}`)
	r := e.must(e.change(tabUser, e.head(), model.NodeAdd{Kind: "service", Slug: "a", Config: cfg}))
	a := r.IDs[0]
	b := e.addNode("b") // no config: no source rows

	var snap struct {
		FieldSources map[string][]sourceRow `json:"fieldSources"`
	}
	if code := e.get("/snapshot", &snap); code != 200 {
		t.Fatalf("status = %d", code)
	}
	if snap.FieldSources == nil {
		t.Fatal("snapshot has no fieldSources")
	}
	got := map[string]string{}
	for _, row := range snap.FieldSources[a] {
		got[row.Path] = row.Source
	}
	if got["/retries"] != "user" || got["/nested/x"] != "user" {
		t.Fatalf("sources of a = %v", snap.FieldSources[a])
	}
	rows, ok := snap.FieldSources[b]
	if !ok || len(rows) != 0 {
		t.Fatalf("sources of b = %v (present=%v), want an empty list", rows, ok)
	}

	// An agent's later write shows as agent; the read is consistent with the
	// nodes in the same response.
	agent := model.Actor{Type: model.ActorAgent, ID: "claude", Session: "s1"}
	// Agents write through MCP, not HTTP, so apply it through the store.
	ch := e.change(agent, e.head(), model.NodeConfigure{ID: a, Patch: json.RawMessage(`{"retries":5}`)})
	if _, err := e.store.Apply(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	e.get("/snapshot", &snap)
	got = map[string]string{}
	for _, row := range snap.FieldSources[a] {
		got[row.Path] = row.Source
	}
	if got["/retries"] != "agent" || got["/nested/x"] != "user" {
		t.Fatalf("sources after agent write = %v", snap.FieldSources[a])
	}
}

// The inspector's semantic writes and the canvas's layout writes go out on
// separate queues. That is safe because the server orders nothing between
// them: layout and ink touch no field, never raise the revision and are
// last-writer-wins, so neither can conflict with a field edit of the same
// block, whatever baseRevision either carries and in whichever order they
// arrive.
func TestLayoutAndFieldEditsOfOneBlockDoNotConflict(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("a")
	base := e.head()

	// A field edit lands first; a layout write that still carries the older
	// base revision is accepted and leaves the revision alone.
	r := e.must(e.change(tabUser, base, model.NodeSetIntent{ID: node, Text: "why"}))
	head := r.Revision
	if r2 := e.must(e.change(tabUser, base, layoutOp(node, 5))); r2.Revision != head {
		t.Fatalf("layout moved the revision: %d -> %d", head, r2.Revision)
	}
	// A layout write lands between a field edit's read and its write: the
	// field edit, still on its older base, is accepted.
	e.must(e.change(tabUser, head, layoutOp(node, 9)))
	e.must(e.change(tabUser, head, model.NodeSetIntent{ID: node, Text: "why again"}))
	if e.head() != head+1 {
		t.Fatalf("head = %d, want %d", e.head(), head+1)
	}
}
