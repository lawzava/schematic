package snapshot_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

// M3 and M8: provenance inside an id-keyed list (a person's rename, the
// LLM's new column) is exported as comments on the fields it names, found by
// item id; the export stays deterministic and the snapshot still restores to
// the same semantic hash.
func TestM3SnapshotExportsIDKeyedProvenanceAndRoundTrips(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	snap, err := src.store.Snapshot(t.Context(), src.project)
	if err != nil {
		t.Fatal(err)
	}
	var data model.Node
	for _, n := range snap.Nodes {
		if n.Slug == "data" {
			data = n
		}
	}
	tables := func(cols string) json.RawMessage {
		return json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[` + cols + `],"access":{"read":"owner","write":"logic-only"}}]}`)
	}
	src.apply(model.NodeConfigure{ID: data.ID, Patch: tables(`{"id":"c-amount","name":"amount_cents","type":"integer","nullable":true}`)})
	src.applyAs(inApp, "Orders need a creation time.", model.NodeConfigure{ID: data.ID,
		Patch: tables(`{"id":"c-amount","name":"amount_cents","type":"integer","nullable":true},{"id":"c-created","name":"created_at","type":"text"}`)})
	g := src.generation("draft")
	tree := src.export(g)
	block := string(tree[".schematic/blocks/data.yaml"])
	for _, want := range []string{
		"name: amount_cents # source: user",
		"name: created_at # source: llm (Orders need a creation time.)",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("data.yaml lacks %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "source of /tables") {
		t.Errorf("an id-keyed field was listed above the config instead of on its key:\n%s", block)
	}
	again, err := snapshot.Export(src.input(g))
	if err != nil || !treesEqual(tree, again) {
		t.Fatalf("export is not deterministic: %v", err)
	}
	fresh := catalogEnv(t)
	if _, err := restoreDir(t, fresh, writeTree(t, tree)); err != nil {
		t.Fatal(err)
	}
	if fresh.hash() != g.SemanticHash {
		t.Fatalf("restored hash = %s, want %s", fresh.hash(), g.SemanticHash)
	}
}
