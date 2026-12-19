package model

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestM3LegacyWholeArrayRowsAreExpanded: a store from before version 5 holds
// whole-array rows at /tables. Opening it spreads each over the leaves of the
// items, by id: the leaves a person changed keep the person's pin and the
// value they replaced, the person's deletion stays pinned, the rest go back
// to the LLM. Opening it again changes nothing. Afterwards the LLM can add a
// column but not undo the person's rename.
func TestM3LegacyWholeArrayRowsAreExpanded(t *testing.T) {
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
	const (
		llmTables  = `[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c2","name":"amount","type":"integer"}]}]`
		userTables = `[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name","type":"text"}]}]`
		replaced   = `{"present":true,"value":` + llmTables + `,"source":"llm","rationale":"the shop needs orders"}`
	)
	for _, q := range []string{
		`INSERT INTO project (id, name, head_revision, created_at) VALUES ('p1', 'one', 2, '2026-11-01T00:00:00Z'), ('p2', 'two', 1, '2026-11-01T00:00:00Z')`,
		`INSERT INTO op (id, project_id, change_id, actor_type, type, payload, base_revision, result_revision, created_at) VALUES
			(1, 'p1', 'ch1', 'llm', 'node.add', '{}', 0, 1, '2026-11-01T00:00:00Z'),
			(2, 'p1', 'ch2', 'user', 'node.configure', '{}', 1, 2, '2026-11-01T00:00:00Z'),
			(3, 'p2', 'ch3', 'llm', 'node.add', '{}', 0, 1, '2026-11-01T00:00:00Z')`,
		`INSERT INTO node (id, project_id, parent_id, kind, kind_version, slug, display_name, config) VALUES
			('` + tid(1) + `', 'p1', NULL, 'data', 1, 'store', 'Store', '{"tables":` + userTables + `}'),
			('` + tid(2) + `', 'p2', NULL, 'data', 1, 'other', 'Other', '{"tables":` + llmTables + `,"keys":["a"]}'),
			('` + tid(3) + `', 'p2', NULL, 'data', 1, 'empty', 'Empty', '{"tables":[]}')`,
		// The person renamed c1 and deleted c2: one row for the whole array.
		`INSERT INTO field_source (owner_id, path, source, op_id, rationale, replaced) VALUES
			('` + tid(1) + `', '/tables', 'user', 2, NULL, '` + replaced + `'),
			('` + tid(2) + `', '/tables', 'llm', 3, 'tables for the shop', NULL),
			('` + tid(2) + `', '/keys', 'llm', 3, NULL, NULL),
			('` + tid(3) + `', '/tables', 'user', 3, NULL, NULL)`,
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
	type row struct {
		src  Source
		op   int64
		why  string
		repl string
	}
	read := func(owner string) map[string]row {
		t.Helper()
		rows, err := s.FieldSources(bg, owner)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]row{}
		for _, r := range rows {
			rr := row{src: r.Source, op: r.OpID, why: r.Rationale}
			if r.Replaced != nil {
				rr.repl = string(r.Replaced.Source) + ":" + string(r.Replaced.Value)
			}
			out[r.Path] = rr
		}
		return out
	}
	want1 := map[string]row{
		"/tables/~[t1]/id":                 {SourceLLM, 2, "the shop needs orders", ""},
		"/tables/~[t1]/name":               {SourceLLM, 2, "the shop needs orders", ""},
		"/tables/~[t1]/columns/~[c1]/id":   {SourceLLM, 2, "the shop needs orders", ""},
		"/tables/~[t1]/columns/~[c1]/type": {SourceLLM, 2, "the shop needs orders", ""},
		"/tables/~[t1]/columns/~[c1]/name": {SourceUser, 2, "", `llm:"first"`},
		// The removed item's fields had the LLM's source: they are its
		// subtree, so the deletion row's own source is default (as
		// recordWrites keeps a deleted object).
		"/tables/~[t1]/columns/~[c2]": {SourceUser, 2, "", `default:{"id":"c2","name":"amount","type":"integer"}`},
	}
	want2 := map[string]row{
		"/keys":                            {SourceLLM, 3, "", ""},
		"/tables/~[t1]/id":                 {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/name":               {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/columns/~[c1]/id":   {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/columns/~[c1]/name": {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/columns/~[c1]/type": {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/columns/~[c2]/id":   {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/columns/~[c2]/name": {SourceLLM, 3, "tables for the shop", ""},
		"/tables/~[t1]/columns/~[c2]/type": {SourceLLM, 3, "tables for the shop", ""},
	}
	// An empty list with nothing it replaced has no leaves: its row stays
	// until the next write into the list expands it.
	want3 := map[string]row{"/tables": {SourceUser, 3, "", ""}}
	check := func() {
		t.Helper()
		for owner, want := range map[string]map[string]row{tid(1): want1, tid(2): want2, tid(3): want3} {
			if got := read(owner); !maps.Equal(got, want) {
				t.Errorf("%s rows = %v\nwant %v", owner, got, want)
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
	if err := expandAllProjects(bg, s.db); err != nil { // idempotent when run again
		t.Fatal(err)
	}
	check()

	// The legacy pin no longer blocks an unrelated column, and still guards
	// the person's rename and deletion.
	ch := func(base int64, patch string) Change {
		return Change{ProjectID: "p1", BaseRevision: base, IdempotencyKey: patch, Actor: llm, Ops: []Op{NodeConfigure{ID: tid(1), Patch: []byte(patch)}}}
	}
	added := `{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name","type":"text"},{"id":"c3","name":"created_at","type":"text"}]}]}`
	if _, err := s.Apply(bg, ch(2, added)); err != nil {
		t.Fatalf("LLM adding a column after the migration: %v", err)
	}
	for _, patch := range []string{
		`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c3","name":"created_at","type":"text"}]}]}`,
		`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name","type":"text"},{"id":"c2","name":"amount","type":"integer"},{"id":"c3","name":"created_at","type":"text"}]}]}`,
	} {
		if _, err := s.Apply(bg, ch(3, patch)); !errors.Is(err, ErrPinned) {
			t.Fatalf("LLM undoing the person's choice %s: %v, want a proposal", patch, err)
		}
	}
	// Reset of the migrated leaf restores the LLM's value.
	if _, err := s.Apply(bg, Change{ProjectID: "p1", BaseRevision: 3, IdempotencyKey: "reset", Actor: user,
		Ops: []Op{FieldReset{OwnerID: tid(1), Path: "/tables/~[t1]/columns/~[c1]/name"}}}); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(bg, "p1")
	if err != nil {
		t.Fatal(err)
	}
	jsonEq(t, snap.Nodes[0].Config, `{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c3","name":"created_at","type":"text"}]}]}`)
}
