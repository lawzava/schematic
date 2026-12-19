package snapshot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

// M8: a node whose config is only valid once the graph is complete (an event
// trigger names a block its logic has an events edge to) restores; restore
// validates against the whole replacement graph, not op by op.
func TestM8RestoresEventTriggers(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	data, logic := nodeID(t, src, "data"), nodeID(t, src, "nightly-report")
	src.apply(model.EdgeConnect{From: logic, FromPort: "events", To: data, ToPort: "events"})
	src.apply(model.NodeAdd{Kind: "trigger.event", Parent: logic, Slug: "on-order", Config: json.RawMessage(fmt.Sprintf(`{"event":"orders.created","source":%q}`, data))})
	g := src.generation("draft")
	dir := writeTree(t, src.export(g))

	fresh := catalogEnv(t)
	if _, err := restoreDir(t, fresh, dir); err != nil {
		t.Fatal(err)
	}
	if fresh.hash() != g.SemanticHash {
		t.Fatal("hash differs after restoring an event trigger")
	}
}

// M8: restore replaces the model by difference, so the notes of nodes that
// survive (same ID) stay, even when their name, intent or config change.
func TestM8RestoreKeepsNotesOfRetainedNodes(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	g := src.generation("draft")
	dir := writeTree(t, src.export(g))
	data, logic := nodeID(t, src, "data"), nodeID(t, src, "nightly-report")
	src.apply(model.NoteAdd{NodeID: data, Body: "Ask about refunds."})
	src.apply(model.NoteAdd{NodeID: logic, Body: "Runs at night."})
	// Drift from the snapshot: renames that swap slugs, a config edit, an
	// intent, a removed edge and a new block.
	users := nodeID(t, src, "users")
	src.apply(
		model.NodeRename{ID: users, Slug: "tmp"},
		model.NodeRename{ID: data, Slug: "users"},
	)
	src.apply(model.NodeRename{ID: users, Slug: "data"})
	src.apply(model.NodeConfigure{ID: logic, Patch: json.RawMessage(`{"retries":0,"timeoutSeconds":5}`)})
	src.apply(model.NodeSetIntent{ID: data, Text: "changed"})
	src.apply(model.NodeAdd{Kind: "data", Slug: "scratch"})
	if src.hash() == g.SemanticHash {
		t.Fatal("no drift")
	}
	for range 2 { // over the drifted model, then over an identical one
		if _, err := restoreDir(t, src, dir); err != nil {
			t.Fatal(err)
		}
		if src.hash() != g.SemanticHash {
			t.Fatal("restore did not give generation N")
		}
		for id, want := range map[string]string{data: "Ask about refunds.", logic: "Runs at night."} {
			notes, err := src.store.Notes(context.Background(), id)
			if err != nil || len(notes) != 1 || notes[0].Body != want {
				t.Fatalf("notes of %s = %+v %v", id, notes, err)
			}
		}
	}
}

// normalizing is a registry that fills a default the snapshot lacks.
type normalizing struct{ model.NopValidator }

func (normalizing) ValidateNode(n model.Node, _ model.ModelView) (json.RawMessage, error) {
	var m map[string]any
	if err := json.Unmarshal(n.Config, &m); err != nil {
		return nil, err
	}
	if _, ok := m["unit"]; !ok {
		m["unit"] = "kelvin"
	}
	return json.Marshal(m)
}

// A restore whose result would not have the generation's semantic hash (the
// registry normalizes a config differently) is refused before it commits.
func TestM8RestoreRefusesAHashMismatchBeforeCommit(t *testing.T) {
	src := newEnv(t, nil)
	src.apply(model.NodeAdd{Kind: "gauge", Slug: "boiler", Config: json.RawMessage(`{"max":90}`)})
	g := src.generation("draft")
	dir := writeTree(t, src.export(g))

	into := newEnv(t, normalizing{})
	into.apply(model.NodeAdd{Kind: "gauge", Slug: "keep", Config: json.RawMessage(`{"unit":"celsius"}`)})
	before, rev := into.hash(), into.head()
	_, err := restoreDir(t, into, dir)
	if err == nil || !strings.Contains(err.Error(), "semantic hash") {
		t.Fatalf("err = %v", err)
	}
	if into.hash() != before || into.head() != rev {
		t.Fatal("a refused restore changed the model")
	}
}
