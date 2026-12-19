package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/lawzava/schematic/snapshot"
)

// A crash between moving the branch and resetting the worktree is repaired at
// the next start, even when no generation is queued.
func TestHistoryStartResetsAStaleWorktree(t *testing.T) {
	s, draft, prod := promoted(t)
	s.ui.Close()
	s.app.close()
	dir := filepath.Join(s.dir, historyDir)
	r, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Reset(&git.ResetOptions{Commit: plumbing.NewHash(draft), Mode: git.HardReset}); err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), plumbing.NewHash(prod))); err != nil {
		t.Fatal(err)
	}
	if clean, _ := snapshot.Clean(dir); clean {
		t.Fatal("the setup did not make the worktree stale")
	}
	b := s.reopen("")
	b.waitFor("the worktree to match HEAD", 10*time.Second, func() bool {
		clean, err := snapshot.Clean(dir)
		return err == nil && clean
	})
}

// Recovery reuses a commit only when its tree is that generation's snapshot:
// a commit whose trailer names prod generation 1 but whose generation.yaml
// says otherwise is ignored, and a new commit is written.
func TestHistoryRecoveryIgnoresACommitThatIsNotTheGeneration(t *testing.T) {
	s, draft, _ := promoted(t)
	s.ui.Close()
	s.app.close()
	forgetCommits(t, s.dir)
	draftTree, err := snapshot.ReadCommit(filepath.Join(s.dir, historyDir), draft)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "history")
	repo, err := snapshot.OpenRepo(other)
	if err != nil {
		t.Fatal(err)
	}
	bogus, err := repo.Commit(draftTree, snapshot.Message(snapshot.Meta{Env: "prod", Seq: 1}), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	b := s.reopen(other)
	b.generationCommit("draft", 1)
	prod := b.generationCommit("prod", 1)
	if prod == bogus {
		t.Fatal("recovery reused a commit that is not prod generation 1")
	}
	tree, err := snapshot.ReadCommit(other, prod)
	if err != nil {
		t.Fatal(err)
	}
	p, err := snapshot.Parse(tree)
	g, gerr := b.app.store.GetGeneration(context.Background(), b.app.project, "prod", 1)
	if err != nil || gerr != nil || p.Generation.Env != "prod" || p.Generation.SemanticHash != g.SemanticHash {
		t.Fatalf("prod commit holds %+v (%v %v)", p, err, gerr)
	}
}
