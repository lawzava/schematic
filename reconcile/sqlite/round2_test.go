package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
	sqlitedriver "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestM10FilteredPlanRejectsConcurrentChange(t *testing.T) {
	for _, change := range []string{
		`CREATE TABLE concurrent(value TEXT)`,
		`DELETE FROM _schematic_owned`,
	} {
		t.Run(change, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, "draft", resource(initial))
			changed := resource(strings.Replace(initial, `"indexes":[]`, `"indexes":[{"id":"one","name":"one","columns":[{"id":"amount-id"}]},{"id":"two","name":"two","columns":[{"id":"amount-id"}]}]`, 1))
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{changed})
			if err != nil || len(p.Steps) != 2 {
				t.Fatalf("plan = %+v, %v", p, err)
			}
			p.Steps = p.Steps[1:]
			exec(t, db, change)
			if err = a.Apply(context.Background(), "draft", p, false); err == nil || !strings.Contains(err.Error(), "stale") {
				t.Fatalf("filtered stale plan = %v", err)
			}
			if count(t, db, `SELECT count(*) FROM sqlite_schema WHERE type='index' AND tbl_name='orders'`) != 0 {
				t.Fatal("stale plan changed schema")
			}
		})
	}
}

func TestM10ApplyRejectsMissingOrMismatchedGuard(t *testing.T) {
	a, _ := setup(t)
	for _, raw := range []string{`{"Env":"draft"}`, `{"Env":"draft","Guard":"invalid"}`} {
		var p reconcile.Plan
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		if err := a.Apply(context.Background(), "draft", p, false); err == nil {
			t.Fatalf("unguarded plan accepted: %s", raw)
		}
	}
}

func TestM10GuardRunsBeforeReorderedSteps(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	p, err := a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Steps = append([]reconcile.Step{{SQL: []string{`INSERT INTO nonexistent VALUES(1)`}}}, p.Steps...)
	exec(t, db, `CREATE TABLE concurrent(value TEXT)`)
	if err = a.Apply(context.Background(), "draft", p, true); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("guard did not run first: %v", err)
	}
	p.Steps = nil
	if err = a.Apply(context.Background(), "draft", p, false); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("empty subset bypassed guard: %v", err)
	}
}

func TestM10IntegerPrimaryKeyPromotion(t *testing.T) {
	for _, hasNull := range []bool{true, false} {
		t.Run(map[bool]string{true: "with_NULL", false: "without_NULL"}[hasNull], func(t *testing.T) {
			a, db := setup(t)
			before := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
			apply(t, a, "draft", before)
			exec(t, db, `INSERT INTO orders VALUES(19),(23)`)
			if hasNull {
				exec(t, db, `INSERT INTO orders VALUES(NULL)`)
			}
			// Rename too: validation must query the physical names, before renames.
			after := resource(strings.ReplaceAll(strings.Replace(string(before.Spec), `"nullable":true`, `"nullable":true,"primary":true`, 1), `"name":"amount"`, `"name":"identifier"`))
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{after})
			if hasNull {
				if err == nil || !strings.Contains(err.Error(), "NULL") || !strings.Contains(err.Error(), "identifier") {
					t.Fatalf("NULL promotion accepted or unclear error: %v", err)
				}
				if count(t, db, `SELECT count(*) FROM orders WHERE amount IS NULL`) != 1 {
					t.Fatal("planning changed NULL values")
				}
				emptyPlan(t, a, before)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Steps) != 2 || p.Steps[1].Action != "rebuild_table" || p.Steps[1].Safety != reconcile.Disruptive {
				t.Fatal(p)
			}
			if err = a.Apply(context.Background(), "draft", p, false); err != nil {
				t.Fatal(err)
			}
			if count(t, db, `SELECT count(*) FROM orders WHERE identifier IN (19,23) AND rowid=identifier`) != 2 {
				t.Fatal("promotion changed values")
			}
			emptyPlan(t, a, after)
		})
	}
}

func TestM10RebuildRefusesDependentViewsAndTriggers(t *testing.T) {
	for _, object := range []string{
		`CREATE VIEW external AS SELECT amount FROM orders`,
		`CREATE VIEW external AS SELECT amount FROM main."OrDeRs"`,
		`CREATE VIEW external AS SELECT amount FROM 'orders'`,
		`CREATE VIEW external AS SELECT amount FROM main.'orders'`,
		"CREATE VIEW external AS SELECT amount FROM `orders`",
		`CREATE VIEW external AS SELECT amount FROM [orders]`,
		`CREATE VIEW intermediate AS SELECT amount FROM orders; CREATE VIEW external AS SELECT * FROM intermediate`,
		`CREATE TRIGGER external AFTER INSERT ON orders BEGIN SELECT 1; END`,
		`CREATE TRIGGER external AFTER INSERT ON 'orders' BEGIN SELECT 1; END`,
		`CREATE TABLE unrelated(value INTEGER); CREATE TRIGGER external AFTER INSERT ON unrelated BEGIN SELECT amount FROM orders; END`,
	} {
		t.Run(object, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, "draft", resource(initial))
			exec(t, db, object)
			changed := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
			if _, err := a.Plan(context.Background(), "draft", []compile.Resource{changed}); err == nil || !strings.Contains(err.Error(), "external") {
				t.Fatalf("dependent object not named: %v", err)
			}
			emptyPlan(t, a, resource(initial))
		})
	}
}

func TestM2RebuildAllowsUnrelatedViews(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `CREATE TABLE old_orders(amount INTEGER); CREATE VIEW external AS SELECT amount, 'orders' AS label FROM old_orders /* orders */ -- orders
`)
	changed := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
	apply(t, a, "draft", changed)
	emptyPlan(t, a, changed)
}

// Include raw schema, ownership metadata and row identities to catch partial
// commits, lost constraints and silent INSERT OR IGNORE row loss.
func databaseSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var snapshots [][][]any
	for _, query := range []string{
		`SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name`,
		`SELECT * FROM _schematic_owned ORDER BY resource_key`,
		`SELECT rowid,amount FROM orders ORDER BY rowid`,
	} {
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		var snapshot [][]any
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			snapshot = append(snapshot, values)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, snapshot)
	}
	raw, err := json.Marshal(snapshots)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestM10ConstraintRebuildRollsBackWholePlan(t *testing.T) {
	for _, tc := range []struct {
		name, rows, constraint string
	}{
		{"NOT NULL", `(19),(NULL),(23)`, `"nullable":false`},
		{"UNIQUE", `(19),(19),(23)`, `"nullable":true,"unique":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, db := setup(t)
			before := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
			apply(t, a, "draft", before)
			exec(t, db, `INSERT INTO orders VALUES`+tc.rows)
			snapshot := databaseSnapshot(t, db)
			after := resource(strings.Replace(string(before.Spec), `"nullable":true`, tc.constraint, 1))
			prior := compile.Resource{Key: "data/audit", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"audit","name":"audit","columns":[{"id":"value","name":"value","type":"INTEGER","nullable":true}]}`)}
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{after, prior})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Steps) != 2 || p.Steps[0].Key != prior.Key || p.Steps[1].Action != "rebuild_table" {
				t.Fatal(p)
			}
			if err = a.Apply(context.Background(), "draft", p, false); err == nil || !strings.Contains(err.Error(), tc.name) {
				t.Fatalf("constraint violation did not abort apply: %v", err)
			}
			if got := databaseSnapshot(t, db); got != snapshot {
				t.Fatalf("transaction changed database:\nbefore %s\nafter  %s", snapshot, got)
			}
			emptyPlan(t, a, before)
		})
	}
}

func TestM10ApplyWhileWriteLockedChangesNothing(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(19),(23)`)
	snapshot := databaseSnapshot(t, db)
	changed := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{changed})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)
	err = a.Apply(context.Background(), "draft", p, false)
	var busy *sqlitedriver.Error
	if !errors.As(err, &busy) || busy.Code() != sqlite3.SQLITE_BUSY {
		t.Fatalf("want SQLITE_BUSY, got %v", err)
	}
	if _, err = conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if got := databaseSnapshot(t, db); got != snapshot {
		t.Fatalf("busy apply changed database:\nbefore %s\nafter  %s", snapshot, got)
	}
	// The unchanged plan succeeds once the lock is released.
	if err = a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	emptyPlan(t, a, changed)
}
