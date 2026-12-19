package snapshot_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/snapshot"
)

// A commit names its generation in a trailer, so the writer finds a commit it
// made before a crash instead of making a second one.
func TestSnapshotRepoFindsAGenerationsCommit(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	g := src.generation("draft")
	tree := src.export(g)
	dir := filepath.Join(t.TempDir(), "history")
	repo, err := snapshot.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta := snapshot.Meta{Env: "draft", Seq: 12, Revision: g.Revision}
	if !strings.Contains(snapshot.Message(meta), "\n\nSchematic-Generation: draft/12\n") {
		t.Fatalf("message = %q", snapshot.Message(meta))
	}
	if got, err := repo.Find("draft", 12); len(got) != 0 || err != nil {
		t.Fatalf("found before commit: %v %v", got, err)
	}
	c, err := repo.Commit(tree, snapshot.Message(meta), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	// A fresh handle, as after a restart, finds it by scanning the history.
	again, err := snapshot.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*snapshot.Repo{repo, again} {
		got, err := r.Find("draft", 12)
		if err != nil || len(got) != 1 || got[0] != c {
			t.Fatalf("find = %q %v, want %s", got, err, c)
		}
		if got, _ := r.Find("prod", 12); len(got) != 0 {
			t.Fatal("found prod/12")
		}
	}
	// The trailer is only a claim: Verify checks the tree.
	if !repo.Verify(c, snapshot.Meta{Env: "draft", Seq: 1, SemanticHash: g.SemanticHash}) {
		t.Fatal("the generation's own commit does not verify")
	}
	if repo.Verify(c, snapshot.Meta{Env: "draft", Seq: 12, SemanticHash: g.SemanticHash}) {
		t.Fatal("a commit verified for a generation its tree is not")
	}
}
