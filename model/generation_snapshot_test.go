package model

import (
	"context"
	"errors"
	"testing"
)

// M5.2: a generation names the database snapshot taken before it applied. The
// reference is set while the generation is being applied and is final with it.
func TestGenerationKeepsItsSnapshotReference(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	g := f.generation("prod", 1, "plan")
	if g.SnapshotRef != "" {
		t.Fatalf("a new generation has snapshot %q", g.SnapshotRef)
	}
	if err := f.FinishGeneration(ctx, g.ID, GenerationApplying, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.SetGenerationSnapshot(ctx, g.ID, "/data/app/snapshots/prod/g00000001"); err != nil {
		t.Fatal(err)
	}
	if err := f.FinishGeneration(ctx, g.ID, GenerationApplied, "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := f.GetGeneration(ctx, f.project, "prod", g.Seq)
	if err != nil || got.SnapshotRef != "/data/app/snapshots/prod/g00000001" {
		t.Fatalf("get = %+v %v", got, err)
	}
	cur, ok, err := f.CurrentGeneration(ctx, f.project, "prod")
	if err != nil || !ok || cur.SnapshotRef != got.SnapshotRef {
		t.Fatalf("current = %+v %v %v", cur, ok, err)
	}
	list, err := f.ListGenerations(ctx, f.project, "prod", 10)
	if err != nil || len(list) != 1 || list[0].SnapshotRef != got.SnapshotRef {
		t.Fatalf("list = %+v %v", list, err)
	}
	// An applied generation is final.
	if err := f.SetGenerationSnapshot(ctx, g.ID, "elsewhere"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a final generation changed its snapshot: %v", err)
	}
	if err := f.SetGenerationSnapshot(ctx, 9999, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown generation: %v", err)
	}
}
