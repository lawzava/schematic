package api

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// M6 (step targets follow renames): read_model, and so the prompt context
// built from it, shows a step's current target after the called block was
// renamed, while the store keeps the name the step was saved with and the ID
// that it resolves by.
func TestM6ReadModelShowsTheCurrentStepTarget(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "target-session")
	id := func(i int) string { return fmt.Sprintf("%026d", i) }
	ops := []model.Op{
		model.NodeAdd{ID: id(1), Kind: "data", Slug: "data", Config: json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"id","type":"text","primary":true}]}]}`)},
		model.NodeAdd{ID: id(2), Kind: "logic", Slug: "report", Config: json.RawMessage(`{}`)},
		model.EdgeConnect{ID: id(3), From: id(2), FromPort: "data-api", To: id(1), ToPort: "data-api", Config: json.RawMessage(`{}`)},
		model.NodeAdd{ID: id(4), Kind: "step.call", Parent: id(2), Slug: "load", Config: json.RawMessage(`{"target":"data","action":"list","table":"orders"}`)},
	}
	applyRaw(t, e, 0, "build", ops...)
	applyRaw(t, e, 1, "rename", model.NodeRename{ID: id(1), Slug: "orders-db"})

	snap, err := e.store.Snapshot(context.Background(), e.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		if n.ID == id(4) && string(n.Config) != `{"action":"list","table":"orders","target":"data","targetId":"`+id(1)+`"}` {
			t.Fatalf("stored = %s", n.Config)
		}
	}
	out, _ := readModelRaw(t, c, map[string]any{})
	for _, raw := range out["nodes"].([]any) {
		n := raw.(map[string]any)
		if n["id"] != id(4) {
			continue
		}
		cfg := n["config"].(map[string]any)
		if cfg["target"] != "orders-db" || cfg["targetId"] != id(1) {
			t.Fatalf("read_model config = %v", cfg)
		}
		return
	}
	t.Fatalf("step missing: %v", out["nodes"])
}
