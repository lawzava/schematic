package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// legacyStore builds a store at schema version 4, runs stmts on it, then opens
// it, which runs version 5.
func legacyStore(t *testing.T, stmts ...string) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := fs.Sub(migrationFS, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub, goose.WithGoMigrations(placementMigration))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

const anchorTables = `[{"id":"t1","name":"orders"}]`

// baselines are replaced values that are no id-keyed list: only a row at the
// list's path can reset the list to them.
var baselines = []string{`null`, `"none"`, `["a","b"]`}

// checkAnchor runs the same story on a store whose node n holds the person's
// tables over baseline, with the person's row at /tables (head revision
// head): the LLM may add a table, may not rename the person's, may not drop
// the list; reset of /tables brings the baseline back.
func checkAnchor(t *testing.T, s *Store, project, n string, head int64, baseline string) {
	t.Helper()
	ch := func(a Actor, base int64, op Op) Change {
		return Change{ProjectID: project, BaseRevision: base, IdempotencyKey: fmt.Sprintf("%s-%d-%v", a.Type, base, op), Actor: a, Ops: []Op{op}}
	}
	row := func(path string) (FieldSource, bool) {
		rows, err := s.FieldSources(bg, n)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Path == path {
				return r, true
			}
		}
		return FieldSource{}, false
	}
	added := `{"tables":[{"id":"t1","name":"orders"},{"id":"t2","name":"invoices"}]}`
	if _, err := s.Apply(bg, ch(llm, head, NodeConfigure{ID: n, Patch: patch(added)})); err != nil {
		t.Fatalf("LLM adding a table over the person's list: %v", err)
	}
	a, ok := row("/tables")
	if !ok || a.Source != SourceUser || a.Replaced == nil || !a.Replaced.Anchor || string(a.Replaced.Value) != baseline {
		t.Fatalf("anchor row = %+v %+v", a, a.Replaced)
	}
	if r, _ := row("/tables/~[t1]/name"); r.Source != SourceUser {
		t.Fatalf("person's table name = %+v", r)
	}
	if r, _ := row("/tables/~[t2]/name"); r.Source != SourceLLM {
		t.Fatalf("LLM's table name = %+v", r)
	}
	for _, p := range []string{`{"tables":[{"id":"t1","name":"sales"},{"id":"t2","name":"invoices"}]}`, `{"tables":null}`} {
		if _, err := s.Apply(bg, ch(llm, head+1, NodeConfigure{ID: n, Patch: patch(p)})); !errors.Is(err, ErrPinned) {
			t.Fatalf("LLM %s: %v, want a proposal", p, err)
		}
	}
	if _, err := s.Apply(bg, ch(user, head+1, FieldReset{OwnerID: n, Path: "/tables"})); err != nil {
		t.Fatalf("reset of the whole list: %v", err)
	}
	snap, err := s.Snapshot(bg, project)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range snap.Nodes {
		if node.ID == n {
			jsonEq(t, node.Config, `{"tables":`+baseline+`}`)
		}
	}
	rows, _ := s.FieldSources(bg, n)
	if len(rows) != 1 || rows[0].Path != "/tables" || rows[0].Source != SourceLLM || rows[0].Replaced != nil {
		t.Fatalf("rows after reset = %+v", rows)
	}
}

// F1, lazy: a person replaced a value that is no id-keyed list with a list.
// The first write into the list keeps the person's row as the list's anchor,
// so the baseline can still be restored.
func TestM3ListOverANonListBaselineKeepsItsReset(t *testing.T) {
	for _, baseline := range baselines {
		t.Run(baseline, func(t *testing.T) {
			f := newFixture(t)
			n := tid(1)
			if _, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(`{"tables":` + baseline + `}`)})); err != nil {
				t.Fatal(err)
			}
			f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"tables":` + anchorTables + `}`)})
			if s := f.sources(n)["/tables"]; s.Source != SourceUser || s.Replaced == nil || string(s.Replaced.Value) != baseline {
				t.Fatalf("person's row = %+v", s)
			}
			checkAnchor(t, f.Store, f.project, n, 2, baseline)
		})
	}
}

// F1, migration: the same with a row from before version 5.
func TestM3LegacyRowOverANonListBaselineKeepsItsReset(t *testing.T) {
	for _, baseline := range baselines {
		t.Run(baseline, func(t *testing.T) {
			repl := `{"present":true,"value":` + baseline + `,"source":"llm","rationale":"why"}`
			s := legacyStore(t,
				`INSERT INTO project (id, name, head_revision, created_at) VALUES ('p1', 'one', 2, '2026-11-01T00:00:00Z')`,
				`INSERT INTO op (id, project_id, change_id, actor_type, type, payload, base_revision, result_revision, created_at) VALUES
					(1, 'p1', 'ch1', 'llm', 'node.add', '{}', 0, 1, '2026-11-01T00:00:00Z'),
					(2, 'p1', 'ch2', 'user', 'node.configure', '{}', 1, 2, '2026-11-01T00:00:00Z')`,
				`INSERT INTO node (id, project_id, parent_id, kind, kind_version, slug, display_name, config) VALUES
					('`+tid(1)+`', 'p1', NULL, 'data', 1, 'store', 'Store', '{"tables":`+anchorTables+`}')`,
				`INSERT INTO field_source (owner_id, path, source, op_id, rationale, replaced) VALUES ('`+tid(1)+`', '/tables', 'user', 2, NULL, '`+repl+`')`)
			rows, err := s.FieldSources(bg, tid(1))
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, r := range rows {
				got[r.Path] = string(r.Source)
				if r.Path == "/tables" && (r.Replaced == nil || !r.Replaced.Anchor || string(r.Replaced.Value) != baseline) {
					t.Fatalf("anchor = %+v", r.Replaced)
				}
			}
			if len(got) != 3 || got["/tables"] != "user" || got["/tables/~[t1]/id"] != "user" || got["/tables/~[t1]/name"] != "user" {
				t.Fatalf("rows after migration = %v", got)
			}
			if err := expandAllProjects(bg, s.db); err != nil { // idempotent
				t.Fatal(err)
			}
			if again, _ := s.FieldSources(bg, tid(1)); len(again) != 3 {
				t.Fatalf("second run changed rows: %+v", again)
			}
			checkAnchor(t, s, "p1", tid(1), 2, baseline)
		})
	}
}

// F5: a list that goes through a value without ids and back. The person's row
// at /tables swallowed the LLM's field rows and replaced an id-keyed list.
// Expanding it keeps the anchor for a whole-list reset, but still compares
// with that list: only the changed name is pinned, it remembers the LLM's
// value and source, and the unchanged id goes back to the LLM.
func TestM3IDListRoundTripKeepsPerFieldResetAfterExpansion(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	if _, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(`{"tables":[{"id":"t1","name":"orders"}]}`)})); err != nil {
		t.Fatal(err)
	}
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"tables":["x"]}`)})
	f.apply(user, 2, NodeConfigure{ID: n, Patch: patch(`{"tables":[{"id":"t1","name":"sales"}]}`)})
	if _, err := f.Apply(bg, f.llmChange(3, NodeConfigure{ID: n, Patch: patch(`{"tables":[{"id":"t1","name":"sales"},{"id":"t2","name":"invoices"}]}`)})); err != nil {
		t.Fatalf("LLM appending a table: %v", err)
	}
	src := f.sources(n)
	if a := src["/tables"]; a.Source != SourceUser || a.Replaced == nil || !a.Replaced.Anchor {
		t.Fatalf("anchor = %+v", a)
	}
	if r := src["/tables/~[t1]/id"]; r.Source != SourceLLM || r.Rationale != "sane default for this task" || r.Replaced != nil {
		t.Fatalf("unchanged id = %+v %+v: pinned needlessly", r, r.Replaced)
	}
	if r := src["/tables/~[t1]/name"]; r.Source != SourceUser || r.Replaced == nil || !r.Replaced.Present ||
		string(r.Replaced.Value) != `"orders"` || r.Replaced.Source != SourceLLM {
		t.Fatalf("changed name = %+v %+v", r, r.Replaced)
	}
	f.apply(user, 4, FieldReset{OwnerID: n, Path: "/tables/~[t1]/name"})
	jsonEq(t, f.node(n).Config, `{"tables":[{"id":"t1","name":"orders"},{"id":"t2","name":"invoices"}]}`)
	if r := f.sources(n)["/tables/~[t1]/name"]; r.Source != SourceLLM || r.Rationale != "sane default for this task" {
		t.Fatalf("name after reset = %+v", r)
	}
	// The anchor still resets the whole list to the LLM's, with its rows.
	f.apply(user, 5, FieldReset{OwnerID: n, Path: "/tables"})
	jsonEq(t, f.node(n).Config, `{"tables":[{"id":"t1","name":"orders"}]}`)
	got := map[string]Source{}
	for p, r := range f.sources(n) {
		got[p] = r.Source
	}
	if len(got) != 2 || got["/tables/~[t1]/id"] != SourceLLM || got["/tables/~[t1]/name"] != SourceLLM {
		t.Fatalf("rows after the whole-list reset = %v", got)
	}
}

// F2: a migrated deletion keeps the removed item's field rows. Reset brings
// them back; a later edit of one field keeps its siblings' sources, and a
// reset of that field restores the LLM's value and source.
func TestM3ResetMigratedDeletionThenEditAndResetAField(t *testing.T) {
	const (
		llmTables  = `[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c2","name":"amount","type":"integer"}]}]`
		userTables = `[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"}]}]`
		c2         = "/tables/~[t1]/columns/~[c2]"
	)
	s := legacyStore(t,
		`INSERT INTO project (id, name, head_revision, created_at) VALUES ('p1', 'one', 2, '2026-11-01T00:00:00Z')`,
		`INSERT INTO op (id, project_id, change_id, actor_type, type, payload, base_revision, result_revision, created_at) VALUES
			(1, 'p1', 'ch1', 'llm', 'node.add', '{}', 0, 1, '2026-11-01T00:00:00Z'),
			(2, 'p1', 'ch2', 'user', 'node.configure', '{}', 1, 2, '2026-11-01T00:00:00Z')`,
		`INSERT INTO node (id, project_id, parent_id, kind, kind_version, slug, display_name, config) VALUES
			('`+tid(1)+`', 'p1', NULL, 'data', 1, 'store', 'Store', '{"tables":`+userTables+`}')`,
		`INSERT INTO field_source (owner_id, path, source, op_id, rationale, replaced) VALUES
			('`+tid(1)+`', '/tables', 'user', 2, NULL, '{"present":true,"value":`+llmTables+`,"source":"llm","rationale":"the shop needs orders"}')`)
	apply := func(a Actor, base int64, op Op) {
		t.Helper()
		if _, err := s.Apply(bg, Change{ProjectID: "p1", BaseRevision: base, IdempotencyKey: fmt.Sprintf("k%d", base), Actor: a, Ops: []Op{op}}); err != nil {
			t.Fatal(err)
		}
	}
	src := func() map[string]FieldSource {
		rows, err := s.FieldSources(bg, tid(1))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]FieldSource{}
		for _, r := range rows {
			out[r.Path] = r
		}
		return out
	}
	apply(user, 2, FieldReset{OwnerID: tid(1), Path: c2})
	rows := src()
	if _, ok := rows[c2]; ok {
		t.Fatalf("a row stays at the restored item: %+v", rows[c2])
	}
	for _, f := range []string{"/id", "/name", "/type"} {
		if r := rows[c2+f]; r.Source != SourceLLM || r.Rationale != "the shop needs orders" {
			t.Fatalf("%s after reset = %+v", f, r)
		}
	}
	apply(user, 3, NodeConfigure{ID: tid(1), Patch: patch(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c2","name":"total","type":"integer"}]}]}`)})
	rows = src()
	if r := rows[c2+"/type"]; r.Source != SourceLLM || r.Rationale != "the shop needs orders" {
		t.Fatalf("sibling after the edit = %+v", r)
	}
	if r := rows[c2+"/name"]; r.Source != SourceUser || r.Replaced == nil || r.Replaced.Source != SourceLLM || string(r.Replaced.Value) != `"amount"` {
		t.Fatalf("edited field = %+v %+v", r, r.Replaced)
	}
	apply(user, 4, FieldReset{OwnerID: tid(1), Path: c2 + "/name"})
	if r := src()[c2+"/name"]; r.Source != SourceLLM || r.Rationale != "the shop needs orders" || r.Replaced != nil {
		t.Fatalf("field after its reset = %+v", r)
	}
	snap, _ := s.Snapshot(bg, "p1")
	jsonEq(t, snap.Nodes[0].Config, `{"tables":`+llmTables+`}`)
}

// F2, the write path: an llm row at the path of an item that exists (here
// written by hand, as a reset of an LLM-sourced deletion leaves it) is spread
// over the item's fields before a person edits one of them.
func TestM3LiveItemRowIsSpreadBeforeAFieldEdit(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(tablesV1)}))
	if _, err := f.db.Exec(`DELETE FROM field_source WHERE owner_id = ? AND path LIKE ?`, n, pC2+"/%"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO field_source (owner_id, path, source, op_id, rationale) VALUES (?, ?, 'llm', 1, 'item why')`, n, pC2); err != nil {
		t.Fatal(err)
	}
	f.apply(user, 1, NodeConfigure{ID: n, Patch: tablesWith(colFirst, `{"id":"c2","name":"total","type":"integer"}`)})
	src := f.sources(n)
	if r := src[pC2+"/type"]; r.Source != SourceLLM || r.Rationale != "item why" {
		t.Fatalf("sibling = %+v", r)
	}
	if r := src[pC2+"/name"]; r.Source != SourceUser || r.Replaced == nil || r.Replaced.Source != SourceLLM {
		t.Fatalf("edited = %+v", r)
	}
	if _, ok := src[pC2]; ok {
		t.Fatal("the item row stays")
	}
}
