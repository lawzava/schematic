package model

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// section10SQL extracts the SQL block of section 10 from the design document.
func section10SQL(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "docs", "block-catalog-and-model.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	i := strings.Index(doc, "## 10. SQLite schema")
	if i < 0 {
		t.Fatal("section 10 not found")
	}
	m := regexp.MustCompile("(?s)```sql\n(.*?)```").FindStringSubmatch(doc[i:])
	if m == nil {
		t.Fatal("section 10 has no sql block")
	}
	return m[1]
}

// shape describes every table of a database: columns, foreign keys, and
// unique keys, in a form that ignores whitespace and comments.
func shape(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	ctx := context.Background()
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'goose_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	out := map[string][]string{}
	for _, tb := range tables {
		var parts []string
		cr, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT name, type, "notnull", COALESCE(dflt_value,''), pk FROM pragma_table_info('%s') ORDER BY cid`, tb))
		if err != nil {
			t.Fatal(err)
		}
		for cr.Next() {
			var name, typ, dflt string
			var nn, pk int
			if err := cr.Scan(&name, &typ, &nn, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			parts = append(parts, fmt.Sprintf("col %s %s notnull=%d default=%q pk=%d", name, typ, nn, dflt, pk))
		}
		cr.Close()
		fr, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT "from", "table", COALESCE("to",'') FROM pragma_foreign_key_list('%s')`, tb))
		if err != nil {
			t.Fatal(err)
		}
		for fr.Next() {
			var from, table, to string
			if err := fr.Scan(&from, &table, &to); err != nil {
				t.Fatal(err)
			}
			parts = append(parts, fmt.Sprintf("fk %s -> %s.%s", from, table, to))
		}
		fr.Close()
		// Unique constraints (origin 'u'), by column list.
		ir, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT name FROM pragma_index_list('%s') WHERE origin = 'u'`, tb))
		if err != nil {
			t.Fatal(err)
		}
		var idx []string
		for ir.Next() {
			var n string
			if err := ir.Scan(&n); err != nil {
				t.Fatal(err)
			}
			idx = append(idx, n)
		}
		ir.Close()
		for _, n := range idx {
			var cols []string
			xr, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT name FROM pragma_index_info('%s') ORDER BY seqno`, n))
			if err != nil {
				t.Fatal(err)
			}
			for xr.Next() {
				var c string
				if err := xr.Scan(&c); err != nil {
					t.Fatal(err)
				}
				cols = append(cols, c)
			}
			xr.Close()
			parts = append(parts, "unique "+strings.Join(cols, ","))
		}
		slices.Sort(parts)
		out[tb] = parts
	}
	return out
}

func TestSchemaMatchesDesignSection10(t *testing.T) {
	ref, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Close()
	ref.SetMaxOpenConns(1)
	if _, err := ref.Exec(section10SQL(t)); err != nil {
		t.Fatalf("section 10 SQL: %v", err)
	}
	want := shape(t, ref)

	s := openTemp(t)
	got := shape(t, s.db)

	for tb, w := range want {
		g, ok := got[tb]
		if !ok {
			t.Errorf("table %s missing from migrated schema", tb)
			continue
		}
		if !slices.Equal(w, g) {
			t.Errorf("table %s differs\nwant %q\n got %q", tb, w, g)
		}
	}
	for tb := range got {
		if _, ok := want[tb]; !ok {
			t.Errorf("table %s is not in section 10", tb)
		}
	}
	// The tables this task cares about are really there.
	for _, tb := range []string{"note", "ink", "op", "node"} {
		if _, ok := got[tb]; !ok {
			t.Errorf("no %s table", tb)
		}
	}
}

func TestMigrationsAreIdempotentAndForeignKeysOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer s.Close()
	var fk int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d, err = %v", fk, err)
	}
	// A foreign key violation is rejected.
	_, err = s.db.Exec(`INSERT INTO node (id, project_id, kind, kind_version, slug, display_name, config) VALUES ('n', 'nope', 'k', 1, 's', 's', '{}')`)
	if err == nil {
		t.Fatal("node with unknown project accepted")
	}
}

func TestNotesAndSessionsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.db, `INSERT INTO project (id, name, created_at) VALUES ('p1', 'demo', '2026-01-01T00:00:00Z')`)
	mustExec(t, s.db, `INSERT INTO node (id, project_id, kind, kind_version, slug, display_name, intent, config) VALUES ('n1', 'p1', 'data', 1, 'orders', 'Orders', 'keeps orders', '{}')`)
	mustExec(t, s.db, `INSERT INTO op (id, project_id, change_id, actor_type, actor_id, session_id, type, payload, base_revision, result_revision, idempotency_key, created_at)
		VALUES (1, 'p1', 'c1', 'agent', 'claude', 'session-x', 'note.add', '{}', 0, 0, 'k1', '2026-01-01T00:00:00Z')`)
	mustExec(t, s.db, `INSERT INTO note (id, node_id, actor_type, actor_id, session_id, body, created_at, resolved) VALUES ('t1', 'n1', 'agent', 'claude', 'session-x', 'why orders?', '2026-01-01T00:00:00Z', 0)`)
	mustExec(t, s.db, `INSERT INTO note (id, node_id, actor_type, actor_id, session_id, body, created_at, resolved) VALUES ('t2', 'n1', 'user', NULL, 'tab-1', 'because', '2026-01-01T00:00:01Z', 1)`)
	mustExec(t, s.db, `INSERT INTO ink (id, project_id, strokes) VALUES ('i1', 'p1', '[[0,0],[1,1]]')`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.db.Query(`SELECT id, actor_type, COALESCE(actor_id,''), COALESCE(session_id,''), body, resolved FROM note WHERE node_id = 'n1' ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, at, aid, sess, body string
		var res int
		if err := rows.Scan(&id, &at, &aid, &sess, &body, &res); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s|%s|%s|%s|%s|%d", id, at, aid, sess, body, res))
	}
	want := []string{"t1|agent|claude|session-x|why orders?|0", "t2|user||tab-1|because|1"}
	if !slices.Equal(got, want) {
		t.Fatalf("notes = %q, want %q", got, want)
	}
	var sess string
	if err := s.db.QueryRow(`SELECT session_id FROM op WHERE id = 1`).Scan(&sess); err != nil || sess != "session-x" {
		t.Fatalf("op session = %q, err = %v", sess, err)
	}
	var intent string
	if err := s.db.QueryRow(`SELECT intent FROM node WHERE id = 'n1'`).Scan(&intent); err != nil || intent != "keeps orders" {
		t.Fatalf("intent = %q, err = %v", intent, err)
	}
	var strokes string
	if err := s.db.QueryRow(`SELECT strokes FROM ink WHERE id = 'i1'`).Scan(&strokes); err != nil || strokes != "[[0,0],[1,1]]" {
		t.Fatalf("strokes = %q, err = %v", strokes, err)
	}
}

func TestOpenRelativePath(t *testing.T) {
	t.Chdir(t.TempDir())
	s, err := Open("rel.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(context.Background(), "p"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat("rel.db"); err != nil {
		t.Fatal(err)
	}
}

func TestTopLevelSlugsAreUnique(t *testing.T) {
	s := openTemp(t)
	mustExec(t, s.db, `INSERT INTO project (id, name, created_at) VALUES ('p1', 'demo', 'x')`)
	ins := `INSERT INTO node (id, project_id, kind, kind_version, slug, display_name, config) VALUES (?, 'p1', 'k', 1, 'same', 'same', '{}')`
	mustExec(t, s.db, ins, "a")
	if _, err := s.db.Exec(ins, "b"); err == nil {
		t.Fatal("duplicate top-level slug accepted")
	}
}

// openTemp opens a store on a fresh file under the test's temp directory.
func openTemp(t *testing.T, opts ...Option) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "model.db"), opts...)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
