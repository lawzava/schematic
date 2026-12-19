package snapshot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/model"
)

// M8 with M6 (step targets follow renames): a snapshot keeps the targetId of
// a step.call, also when the called block was renamed after the step was
// saved. Restore keeps node IDs, so the ID still names the block in a fresh
// project, the restored model has the generation's hash (restore stores the
// config as it was, without refreshing the target), and the next write of
// the step there takes the current slug.
func TestM8SnapshotKeepsStepTargetIDs(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	data, step := nodeID(t, src, "data"), ""
	snap, err := src.store.Snapshot(context.Background(), src.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		if n.Slug == "yesterdays-orders" {
			step = n.ID
		}
	}
	src.apply(model.NodeRename{ID: data, Slug: "shop"})
	g := src.generation("draft")
	tree := src.export(g)
	found := false
	for _, b := range tree {
		found = found || bytes.Contains(b, []byte(`targetId: `+data)) || bytes.Contains(b, []byte(`"targetId": "`+data+`"`))
	}
	if !found {
		t.Fatalf("no file of the snapshot keeps targetId %s", data)
	}

	fresh := catalogEnv(t)
	if _, err := restoreDir(t, fresh, writeTree(t, tree)); err != nil {
		t.Fatal(err)
	}
	if fresh.hash() != g.SemanticHash {
		t.Fatal("hash differs after restoring a step with targetId")
	}
	cfg := func() map[string]any {
		snap, err := fresh.store.Snapshot(context.Background(), fresh.project)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range snap.Nodes {
			if n.ID == step {
				var c map[string]any
				if err := json.Unmarshal(n.Config, &c); err != nil {
					t.Fatal(err)
				}
				return c
			}
		}
		t.Fatalf("step %s missing after restore", step)
		return nil
	}
	if c := cfg(); c["targetId"] != data || c["target"] != "data" {
		t.Fatalf("restored step = %v", c)
	}
	fresh.apply(model.NodeConfigure{ID: step, Patch: json.RawMessage(`{"input":{"limit":10}}`)})
	if c := cfg(); c["targetId"] != data || c["target"] != "shop" {
		t.Fatalf("step after a write = %v", c)
	}
}
