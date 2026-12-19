package snapshot_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

// A retained node is never removed, even when no merge patch can express its
// new config (a null value): its config is replaced in place and its notes
// stay.
func TestM8RestoreReplacesANullConfigInPlace(t *testing.T) {
	src := catalogEnv(t)
	logic := src.apply(model.NodeAdd{Kind: "logic", Slug: "api"}).IDs[0]
	reply := src.apply(model.NodeAdd{Kind: "step.respond", Parent: logic, Slug: "reply", Config: json.RawMessage(`{"status":200,"body":null}`)}).IDs[0]
	g := src.generation("draft")
	dir := writeTree(t, src.export(g))
	src.apply(model.NoteAdd{NodeID: reply, Body: "Keep me."})
	src.apply(model.NodeConfigure{ID: reply, Patch: json.RawMessage(`{"body":"changed"}`)})
	if _, err := restoreDir(t, src, dir); err != nil {
		t.Fatal(err)
	}
	if src.hash() != g.SemanticHash {
		t.Fatal("hash differs")
	}
	notes, err := src.store.Notes(context.Background(), reply)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v %v", notes, err)
	}
}

// toggle is a registry that starts rejecting gauges when told to.
type toggle struct {
	model.NopValidator
	reject atomic.Bool
}

func (v *toggle) ValidateNode(n model.Node, m model.ModelView) (json.RawMessage, error) {
	if v.reject.Load() && n.Kind == "gauge" {
		return nil, errors.New("gauges are retired")
	}
	return v.NopValidator.ValidateNode(n, m)
}

// A replacement validates every node of the final model, the retained ones
// too, even when the restore only moves layout.
func TestM8RestoreValidatesRetainedNodes(t *testing.T) {
	v := &toggle{}
	e := newEnv(t, v)
	id := e.apply(model.NodeAdd{Kind: "gauge", Slug: "boiler"}).IDs[0]
	e.apply(model.LayoutSet{NodeID: id, X: 1, Y: 2, W: 3, H: 4})
	dir := writeTree(t, e.export(e.generation("draft")))
	e.apply(model.LayoutSet{NodeID: id, X: 50, Y: 60, W: 3, H: 4})
	v.reject.Store(true)
	_, err := restoreDir(t, e, dir)
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("err = %v", err)
	}
	if l, _ := e.store.Layouts(context.Background(), e.project); len(l) != 1 || l[0].X != 50 {
		t.Fatalf("a refused restore moved the layout: %+v", l)
	}
}

// Every restore is its own change: restoring the same snapshot again at the
// same revision is not a replay of the earlier restore.
func TestM8RepeatedRestoresAreNotReplays(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	dir := writeTree(t, src.export(src.generation("draft")))
	into := catalogEnv(t)
	if _, err := restoreDir(t, into, dir); err != nil {
		t.Fatal(err)
	}
	data := nodeID(t, into, "data")
	for i := range 2 {
		into.apply(model.LayoutSet{NodeID: data, X: 999, Y: 999, W: 1, H: 1}) // not semantic: same revision
		if _, err := restoreDir(t, into, dir); err != nil {
			t.Fatalf("restore %d: %v", i+2, err)
		}
		ls, _ := into.store.Layouts(context.Background(), into.project)
		for _, l := range ls {
			if l.NodeID == data && l.X != 120 {
				t.Fatalf("restore %d did not put the layout back: %+v", i+2, l)
			}
		}
	}
}

// A temporary slug never collides with a sibling's slug, whatever it is.
func TestM8RestoreTemporarySlugsAvoidSiblings(t *testing.T) {
	e := newEnv(t, nil)
	a := e.apply(model.NodeAdd{Kind: "anything", Slug: "a"}).IDs[0]
	e.apply(model.NodeAdd{Kind: "anything", Slug: "restore-" + strings.ToLower(a)})
	e.apply(model.NodeAdd{Kind: "anything", Slug: "restore-1"})
	g := e.generation("draft")
	dir := writeTree(t, e.export(g))
	e.apply(model.NodeRename{ID: a, Slug: "x"})
	if _, err := restoreDir(t, e, dir); err != nil {
		t.Fatal(err)
	}
	if e.hash() != g.SemanticHash {
		t.Fatal("hash differs")
	}
}

// A crash between moving the branch and resetting the worktree leaves the
// worktree behind; opening the history puts it back on HEAD.
func TestSnapshotOpenRepoResetsAStaleWorktree(t *testing.T) {
	src := catalogEnv(t)
	src.system()
	t1 := src.export(src.generation("draft"))
	src.apply(model.NodeRemove{ID: nodeID(t, src, "users")})
	t2 := src.export(src.generation("prod"))
	dir := filepath.Join(t.TempDir(), "history")
	repo, err := snapshot.OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	var commits []plumbing.Hash
	for i, tr := range []snapshot.Tree{t1, t2} {
		c, err := repo.Commit(tr, snapshot.Message(snapshot.Meta{Env: "draft", Seq: int64(i + 1)}), when)
		if err != nil {
			t.Fatal(err)
		}
		commits = append(commits, plumbing.NewHash(c))
	}
	// The crash state: the branch names the second commit, the index and the
	// worktree still hold the first.
	r, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Reset(&git.ResetOptions{Commit: commits[0], Mode: git.HardReset}); err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), commits[1])); err != nil {
		t.Fatal(err)
	}
	if clean, _ := snapshot.Clean(dir); clean {
		t.Fatal("the setup did not make the worktree stale")
	}
	if _, err := snapshot.OpenRepo(dir); err != nil {
		t.Fatal(err)
	}
	clean, err := snapshot.Clean(dir)
	got, rerr := snapshot.ReadDir(dir)
	if err != nil || rerr != nil || !clean || !treesEqual(got, t2) {
		t.Fatalf("after open: clean %v %v, read %v", clean, err, rerr)
	}
}
