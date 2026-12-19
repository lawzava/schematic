package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/lawzava/schematic/model/grid"
)

// Issue #103: the store places every top-level node it adds without a
// layout, in the same transaction, on the grid the canvas used to compute:
// the first cell, row by row, that comes within grid.Margin of no stored
// layout. Every tab then draws the same stored positions.

func (f *fixture) layouts() map[string]Layout {
	f.t.Helper()
	ls, err := f.Layouts(bg, f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	m := map[string]Layout{}
	for _, l := range ls {
		m[l.NodeID] = l
	}
	return m
}

func cell(id string, i int) Layout {
	x, y := grid.Cell(i)
	return Layout{NodeID: id, X: x, Y: y, W: grid.DefaultW, H: grid.DefaultH}
}

func addOps(ids ...int) []Op {
	var ops []Op
	for _, i := range ids {
		ops = append(ops, NodeAdd{ID: tid(i), Kind: "data", Slug: fmt.Sprintf("b%d", i)})
	}
	return ops
}

// sameExcept fails when a node other than skip has a layout that differs.
func sameExcept(t *testing.T, before, after map[string]Layout, skip ...string) {
	t.Helper()
outer:
	for id, l := range before {
		for _, s := range skip {
			if id == s {
				continue outer
			}
		}
		if after[id] != l {
			t.Errorf("%s moved from %+v to %+v", id, l, after[id])
		}
	}
}

func TestNodeAddedWithoutLayoutGetsAStoredCell(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, addOps(1)...)
	if got := f.layouts(); len(got) != 1 || got[tid(1)] != cell(tid(1), 0) {
		t.Fatalf("layouts = %+v, want cell 0", got)
	}
}

func TestNodesAddedInOneChangeGetDistinctCellsInIDOrder(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, addOps(3, 1, 2)...)
	got := f.layouts()
	for i, id := range []string{tid(1), tid(2), tid(3)} {
		if got[id] != cell(id, i) {
			t.Errorf("%s = %+v, want cell %d", id, got[id], i)
		}
	}
}

// Issue #125: placement is the same for every writer and every store, and
// it uses two columns, so the blocks fit a phone's width at the readable
// zoom. Two stores given the same change store the same layouts.
func TestIssue125PlacementIsDeterministicInTwoColumns(t *testing.T) {
	a, b := newFixture(t), newFixture(t)
	a.apply(user, 0, addOps(5, 3, 1, 4, 2)...)
	b.apply(agentA, 0, addOps(2, 4, 1, 3, 5)...)
	la, lb := a.layouts(), b.layouts()
	cols := map[float64]bool{}
	for i := 1; i <= 5; i++ {
		id := tid(i)
		if la[id] != lb[id] || la[id] != cell(id, i-1) {
			t.Errorf("%s = %+v and %+v, want cell %d", id, la[id], lb[id], i-1)
		}
		cols[la[id].X] = true
	}
	if len(cols) != 2 {
		t.Fatalf("five blocks use %d columns, want 2: %+v", len(cols), la)
	}
}

func TestPlacementAvoidsAStoredLayout(t *testing.T) {
	f := newFixture(t)
	// tid(1) is set over cell 0 in the change that adds it: the set wins.
	f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "data", Slug: "a"}, LayoutSet{NodeID: tid(1), X: 50, Y: 50, W: 100, H: 50})
	f.apply(user, 1, addOps(2)...)
	got := f.layouts()
	if got[tid(1)].X != 50 || got[tid(1)].W != 100 {
		t.Fatalf("explicit layout lost: %+v", got[tid(1)])
	}
	if got[tid(2)] != cell(tid(2), 1) {
		t.Fatalf("tid(2) = %+v, want cell 1", got[tid(2)])
	}
}

func TestChildNodesGetNoLayout(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "logic", Slug: "l"}, NodeAdd{ID: tid(2), Parent: tid(1), Kind: "trigger.http", Slug: "t"})
	if got := f.layouts(); len(got) != 1 || got[tid(1)] != cell(tid(1), 0) {
		t.Fatalf("layouts = %+v", got)
	}
}

// The oracle of issue #103: a layout set for one block moves no other block.
func TestIssue103LayoutSetOfOneBlockMovesNoOther(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, addOps(1, 2, 3, 4)...)
	before := f.layouts()
	if len(before) != 4 {
		t.Fatalf("layouts = %+v, want 4", before)
	}
	f.apply(agentA, 1, LayoutSet{NodeID: tid(2), X: 900, Y: 900, W: 176, H: 96})
	after := f.layouts()
	sameExcept(t, before, after, tid(2))
	if after[tid(2)].X != 900 {
		t.Fatalf("tid(2) = %+v", after[tid(2)])
	}
}

func TestDeletingABlockMovesNoOther(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, addOps(1, 2, 3)...)
	before := f.layouts()
	if len(before) != 3 {
		t.Fatalf("layouts = %+v, want 3", before)
	}
	f.apply(user, 1, NodeRemove{ID: tid(1)})
	after := f.layouts()
	sameExcept(t, before, after, tid(1))
	if _, ok := after[tid(1)]; ok {
		t.Fatal("the removed block kept its layout")
	}
	// The freed cell goes to the next new block; nothing else moves.
	f.apply(user, 2, addOps(9)...)
	again := f.layouts()
	sameExcept(t, after, again)
	if again[tid(9)] != cell(tid(9), 0) {
		t.Fatalf("tid(9) = %+v, want the freed cell 0", again[tid(9)])
	}
}

func TestAddingABlockWithALowerIDMovesNoOther(t *testing.T) {
	f := newFixture(t)
	f.apply(user, 0, addOps(5, 6, 7)...)
	before := f.layouts()
	if len(before) != 3 {
		t.Fatalf("layouts = %+v, want 3", before)
	}
	f.apply(user, 1, addOps(1)...)
	after := f.layouts()
	sameExcept(t, before, after)
	if after[tid(1)] != cell(tid(1), 3) {
		t.Fatalf("tid(1) = %+v, want cell 3", after[tid(1)])
	}
}

// M1: placement is presentation. A node placed by the store and the same node
// with an explicit layout give the same semantic hash and revision, and no
// generation; the snapshot carries the position, so every reader agrees.
func TestM1PlacementIsNotSemantic(t *testing.T) {
	placed, explicit := newFixture(t), newFixture(t)
	placed.apply(user, 0, addOps(1, 2)...)
	explicit.apply(user, 0, append(addOps(1, 2), LayoutSet{NodeID: tid(1), X: 7, Y: 7}, LayoutSet{NodeID: tid(2), X: 9, Y: 9})...)
	if placed.hash() != explicit.hash() || placed.head() != 1 || explicit.head() != 1 {
		t.Fatalf("hash or revision depends on placement: %s %s, heads %d %d", placed.hash(), explicit.hash(), placed.head(), explicit.head())
	}
	for _, f := range []*fixture{placed, explicit} {
		if g := countRows(t, f, `SELECT COUNT(*) FROM generation`); g != 0 {
			t.Fatalf("%d generations", g)
		}
		if n := countRows(t, f, `SELECT COUNT(*) FROM op`); n != 2 && n != 4 {
			t.Fatalf("placement wrote op rows: %d", n)
		}
	}
	snap, err := placed.Snapshot(bg, placed.project)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(snap)
	if placed.layouts()[tid(2)] != cell(tid(2), 1) || len(snap.Nodes) != 2 || len(b) == 0 {
		t.Fatalf("snapshot = %s", b)
	}
}

// Existing data: a store created before placement has top-level nodes with
// no layout. Opening it places them once, in ID order, around the stored
// layouts; opening it again changes nothing.
func TestPlacementMigrationPlacesExistingNodesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := fs.Sub(migrationFS, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO project (id, name, head_revision, created_at) VALUES ('p1', 'one', 1, '2026-11-01T00:00:00Z'), ('p2', 'two', 1, '2026-11-01T00:00:00Z')`,
		`INSERT INTO node (id, project_id, parent_id, kind, kind_version, slug, display_name, config) VALUES
			('` + tid(3) + `', 'p1', NULL, 'data', 1, 'c', 'C', '{}'),
			('` + tid(1) + `', 'p1', NULL, 'data', 1, 'a', 'A', '{}'),
			('` + tid(2) + `', 'p1', NULL, 'data', 1, 'b', 'B', '{}'),
			('` + tid(4) + `', 'p1', '` + tid(1) + `', 'step.map', 1, 'm', 'M', '{}'),
			('` + tid(5) + `', 'p2', NULL, 'data', 1, 'e', 'E', '{}')`,
		// b was moved by hand over cell 0.
		`INSERT INTO layout (node_id, x, y, w, h) VALUES ('` + tid(2) + `', 60, 60, 176, 96)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]Layout{
		"p1": {tid(1): cell(tid(1), 1), tid(2): {NodeID: tid(2), X: 60, Y: 60, W: 176, H: 96}, tid(3): cell(tid(3), 2)},
		"p2": {tid(5): cell(tid(5), 0)},
	}
	check := func() {
		t.Helper()
		for p, w := range want {
			ls, err := s.Layouts(bg, p)
			if err != nil {
				t.Fatal(err)
			}
			if len(ls) != len(w) {
				t.Fatalf("%s layouts = %+v, want %+v", p, ls, w)
			}
			for _, l := range ls {
				if w[l.NodeID] != l {
					t.Errorf("%s: %s = %+v, want %+v", p, l.NodeID, l, w[l.NodeID])
				}
			}
		}
	}
	check()
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check()
	if err := placeAllProjects(bg, s.db); err != nil { // idempotent when run again
		t.Fatal(err)
	}
	check()
}
