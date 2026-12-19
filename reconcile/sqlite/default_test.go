package sqlite_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/internal/sqldefault"
)

// Issue #126 item 4: a text default as a person types it, normalized by
// kinds (internal/sqldefault), reaches the table as that text: in the DDL
// DEFAULT of a new table, and in the existing rows when the column is added
// to a table with rows. Quotes and statement fragments stay text.
func TestNormalizedTextDefaultRoundTrips(t *testing.T) {
	for _, typed := range []string{"unknown", "O'Brien", `x'); DROP TABLE t;--`, `"quoted"`, "1.50", "two\nlines"} {
		t.Run(typed, func(t *testing.T) {
			raw, _ := json.Marshal(typed)
			def, err := sqldefault.Normalize("text", raw)
			if err != nil {
				t.Fatal(err)
			}
			column := `{"id":"c-status","name":"status","type":"TEXT","nullable":false,"default":` + string(def) + `}`
			a, db := setup(t)
			// A new table: the DDL default fills an inserted row.
			apply(t, a, "draft", owned("shop", "t-new", "fresh", idColumn+","+column))
			exec(t, db, `INSERT INTO fresh (id) VALUES ('a')`)
			var got string
			if err := db.QueryRow(`SELECT status FROM fresh`).Scan(&got); err != nil || got != typed {
				t.Fatalf("inserted row = %q, %v; want %q", got, err, typed)
			}
			// A table with rows: the added required column takes the default.
			apply(t, a, "draft", owned("shop", "t-new", "fresh", idColumn+","+column), owned("shop", "t-old", "old", idColumn))
			exec(t, db, `INSERT INTO old (id) VALUES ('b')`)
			apply(t, a, "draft", owned("shop", "t-new", "fresh", idColumn+","+column), owned("shop", "t-old", "old", idColumn+","+column))
			if err := db.QueryRow(`SELECT status FROM old`).Scan(&got); err != nil || got != typed {
				t.Fatalf("existing row = %q, %v; want %q", got, err, typed)
			}
			if count(t, db, `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('fresh','old')`) != 2 {
				t.Fatal("a table is missing")
			}
		})
	}
}

// Review of issue #126: a default stored without kinds' normalization (a
// restore, a replacement, an older model) that is not one SQL literal is
// refused by the literal validator on every path: creating a table, adding a
// column, rebuilding a table. Its block fails; its text never reaches a plan
// step, and the database is unchanged.
func TestHostileStoredDefaultNeverReachesDDL(t *testing.T) {
	hostile := []string{
		`"x'); DROP TABLE victim;--"`,
		`"unknown"`,
		`"1; DROP TABLE victim"`,
		`"CURRENT_TIMESTAMP"`,
		`"'a'||(SELECT name FROM sqlite_schema)||'b'"`,
		`"'a' ); DROP TABLE victim; --'"`,
		`"'a\u0000b'"`,
		`{"x":1}`,
	}
	for _, def := range hostile {
		t.Run(def, func(t *testing.T) {
			bad := `{"id":"c-bad","name":"bad","type":"TEXT","nullable":true,"default":` + def + `}`
			for _, path := range []struct {
				name            string
				before, desired compile.Resource
			}{
				{"create", compile.Resource{}, owned("shop", "t-new", "fresh", idColumn+","+bad)},
				{"alter", owned("shop", "t-new", "fresh", idColumn), owned("shop", "t-new", "fresh", idColumn+","+bad)},
				// Nullable off on the existing column forces a rebuild.
				{"rebuild", owned("shop", "t-new", "fresh", idColumn), owned("shop", "t-new", "fresh", `{"id":"c-id","name":"id","type":"TEXT","nullable":false,"default":"'x'"}`+","+bad)},
			} {
				a, db := setup(t)
				victim := owned("other", "t-victim", "victim", idColumn)
				if path.before.Key != "" {
					apply(t, a, "draft", path.before, victim)
					exec(t, db, `INSERT INTO fresh (id) VALUES ('kept')`)
				} else {
					apply(t, a, "draft", victim)
				}
				var schema string
				if err := db.QueryRow(`SELECT group_concat(sql, ';') FROM sqlite_schema`).Scan(&schema); err != nil {
					t.Fatal(err)
				}
				p := planIsolated(t, a, []compile.Resource{path.desired, victim}, map[string]string{"shop/table.t-new": "default must be a SQL literal"})
				for _, st := range p.Steps {
					t.Fatalf("%s: a step was planned: %+v", path.name, st)
				}
				if err := a.Apply(context.Background(), "draft", p, true); err != nil {
					t.Fatal(err)
				}
				var after string
				if err := db.QueryRow(`SELECT group_concat(sql, ';') FROM sqlite_schema`).Scan(&after); err != nil || after != schema {
					t.Fatalf("%s: schema changed:\n%s\n->\n%s (%v)", path.name, schema, after, err)
				}
			}
		})
	}
}
