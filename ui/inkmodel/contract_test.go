//go:build !js

package inkmodel_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/ui/inkmodel"
)

// TestM1InkNeverChangesSemantics runs the actual UI encoding through the
// model operation layer; ink must not create a semantic revision or hash.
func TestM1InkNeverChangesSemantics(t *testing.T) {
	ctx := context.Background()
	store, err := model.Open(filepath.Join(t.TempDir(), "ink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project, err := store.CreateProject(ctx, "ink test")
	if err != nil {
		t.Fatal(err)
	}
	actor := model.Actor{Type: model.ActorUser, Session: "tab-test"}
	semantic, err := store.Apply(ctx, model.Change{ProjectID: project.ID, Actor: actor, IdempotencyKey: "semantic", Ops: []model.Op{model.NodeAdd{Kind: "data", Slug: "orders"}}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.SemanticHash(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	s := inkmodel.Stroke{Points: []inkmodel.Point{{X: 1, Y: 2, Pressure: .7, TiltX: 20}, {X: 10, Y: 4, Pressure: .3, TiltY: -30}}}
	args, err := inkmodel.AddArgs(inkmodel.NewID(), s)
	if err != nil {
		t.Fatal(err)
	}
	add, err := model.DecodeOp("ink.add", args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.Apply(ctx, model.Change{ProjectID: project.ID, BaseRevision: 0, Actor: actor, IdempotencyKey: "ink-add", Ops: []model.Op{add}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.Ink(ctx, project.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("stored ink = %+v %v", rows, err)
	}
	var submitted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &submitted); err != nil || submitted.ID == "" || rows[0].ID != submitted.ID {
		t.Fatalf("client-generated stroke id not echoed: args=%s rows=%+v err=%v", args, rows, err)
	}
	var stored inkmodel.Stroke
	if err := json.Unmarshal(rows[0].Strokes, &stored); err != nil || stored.Points[0] != s.Points[0] {
		t.Fatalf("metadata not roundtripped: %+v %v", stored, err)
	}
	if result.Revision != semantic.Revision {
		t.Fatalf("add revision=%d want %d", result.Revision, semantic.Revision)
	}
	remove, err := model.DecodeOp("ink.remove", inkmodel.RemoveArgs(rows[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	result, err = store.Apply(ctx, model.Change{ProjectID: project.ID, BaseRevision: 0, Actor: actor, IdempotencyKey: "ink-remove", Ops: []model.Op{remove}})
	if err != nil {
		t.Fatal(err)
	}
	after, err := store.SemanticHash(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Revision != semantic.Revision || after != before {
		t.Fatalf("ink changed semantics: revision %d/%d hash %s/%s", result.Revision, semantic.Revision, before, after)
	}
	rows, err = store.Ink(ctx, project.ID)
	if err != nil || len(rows) != 0 {
		t.Fatalf("erase didn't persist: %+v %v", rows, err)
	}
}
