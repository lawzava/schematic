package model

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// M5.6: the text snapshot's git commit is stored on its generation after the
// apply, and every read returns it.
func TestGenerationGitCommitIsRecordedAfterTheApply(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "shop", Config: json.RawMessage(`{}`)})
	g := f.generation("draft", 1, "")
	if err := f.FinishGeneration(ctx, g.ID, GenerationApplied, "applied"); err != nil {
		t.Fatal(err)
	}
	commit := "0123456789abcdef0123456789abcdef01234567"
	if err := f.SetGenerationCommit(ctx, g.ID, commit); err != nil {
		t.Fatal(err)
	}
	got, err := f.GetGeneration(ctx, f.project, "draft", g.Seq)
	if err != nil || got.GitCommit != commit {
		t.Fatalf("GetGeneration = %+v %v", got, err)
	}
	cur, ok, err := f.CurrentGeneration(ctx, f.project, "draft")
	if err != nil || !ok || cur.GitCommit != commit {
		t.Fatalf("CurrentGeneration = %+v %v %v", cur, ok, err)
	}
	list, err := f.ListGenerations(ctx, f.project, "draft", 5)
	if err != nil || len(list) != 1 || list[0].GitCommit != commit {
		t.Fatalf("ListGenerations = %+v %v", list, err)
	}
	if err := f.SetGenerationCommit(ctx, 999, commit); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown generation: %v", err)
	}
}

// Applied generations without a snapshot commit are the history's durable
// queue (M5.6): they are listed oldest first, across environments, until a
// commit (or a failure) is recorded.
func TestGenerationsAwaitingACommitAreListedOldestFirst(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.apply(user, 0, NodeAdd{Kind: "data", Slug: "shop", Config: json.RawMessage(`{}`)})
	d := f.generation("draft", 1, "")
	p := f.generation("prod", 1, "")
	planned := f.generation("prod", 1, "")
	for _, g := range []Generation{d, p} {
		if err := f.FinishGeneration(ctx, g.ID, GenerationApplied, ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.GenerationsAwaitingCommit(ctx, f.project)
	if err != nil || len(got) != 2 || got[0].ID != d.ID || got[1].ID != p.ID || got[1].Env != "prod" {
		t.Fatalf("awaiting = %+v %v (planned %d excluded)", got, err, planned.ID)
	}
	if err := f.SetGenerationCommit(ctx, d.ID, "failed: disk full"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.GenerationsAwaitingCommit(ctx, f.project); len(got) != 1 || got[0].ID != p.ID {
		t.Fatalf("awaiting after a record = %+v", got)
	}
}
