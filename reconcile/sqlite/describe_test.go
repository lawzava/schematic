package sqlite_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// M2.6: the confirmation dialog words a destructive step with the table name
// and how many rows it holds.
func TestM26DescribeDropNamesTableAndRows(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(1)`)
	exec(t, db, `INSERT INTO orders VALUES(2)`)
	p, err := a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Destructive {
		t.Fatalf("plan = %+v", p)
	}
	if got := a.Describe(context.Background(), "draft", p.Steps[0]); got != "Drop table orders (2 rows)" {
		t.Fatalf("Describe = %q", got)
	}
	exec(t, db, `DELETE FROM orders WHERE 1`)
	if got := a.Describe(context.Background(), "draft", p.Steps[0]); got != "Drop table orders (2 rows)" {
		t.Fatalf("description changed after planning: %q", got)
	}
	p, err = a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Describe(context.Background(), "draft", p.Steps[0]); got != "Drop table orders (0 rows)" {
		t.Fatalf("Describe empty = %q", got)
	}
	exec(t, db, `INSERT INTO orders VALUES(1)`)
	p, err = a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Describe(context.Background(), "draft", p.Steps[0]); got != "Drop table orders (1 row)" {
		t.Fatalf("Describe single = %q", got)
	}
}

func TestM10RowCountGuard(t *testing.T) {
	for _, action := range []string{"drop", "rename", "rename and retype"} {
		t.Run(action, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, "draft", resource(initial))
			exec(t, db, `INSERT INTO orders VALUES(1)`)
			var desired []compile.Resource
			if action != "drop" {
				spec := strings.Replace(initial, `"orders"`, `"sales"`, 1)
				if action == "rename and retype" {
					spec = strings.Replace(spec, "INTEGER", "TEXT", 1)
				}
				desired = []compile.Resource{resource(spec)}
			}
			p, err := a.Plan(t.Context(), "draft", desired)
			if err != nil {
				t.Fatal(err)
			}
			exec(t, db, `INSERT INTO orders VALUES(2)`)
			err = a.Apply(t.Context(), "draft", p, true)
			if action == "rename" {
				if err != nil || count(t, db, `SELECT count(*) FROM sales`) != 2 {
					t.Fatalf("safe rename: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "stale") {
				t.Fatalf("destructive apply: %v", err)
			}
			if count(t, db, `SELECT count(*) FROM orders`) != 2 {
				t.Fatal("stale plan lost rows")
			}
		})
	}
}

func TestM10FilteredDropDoesNotGuardUnrelatedRows(t *testing.T) {
	a, db := setup(t)
	other := resource(strings.ReplaceAll(initial, "orders", "sales"))
	other.Key = "data/table.sales"
	apply(t, a, "draft", resource(initial), other)
	p, err := a.Plan(t.Context(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Steps = slices.DeleteFunc(p.Steps, func(s reconcile.Step) bool { return s.Key == other.Key })
	exec(t, db, `INSERT INTO sales VALUES(1)`)
	fresh, err := a.Plan(t.Context(), "draft", nil)
	if err != nil || fresh.Guard != p.Guard {
		t.Errorf("filtered row count changed the shared guard: %v", err)
	}
	if err := a.Apply(t.Context(), "draft", p, true); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT count(*) FROM sales`) != 1 || count(t, db, `SELECT count(*) FROM sqlite_schema WHERE name='orders'`) != 0 {
		t.Fatal("expected only orders to be dropped")
	}
}

func TestM10DisruptiveRebuildAllowsInserts(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	nullable := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
	p, err := a.Plan(t.Context(), "draft", []compile.Resource{nullable})
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Disruptive || p.Steps[0].Action != "rebuild_table" {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	exec(t, db, `INSERT INTO orders VALUES(7)`)
	if err := a.Apply(t.Context(), "draft", p, false); err != nil || count(t, db, `SELECT amount FROM orders`) != 7 {
		t.Fatalf("rebuild: %v", err)
	}
}

func TestM10ApplyWaitsForConcurrentWriter(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	p, err := a.Plan(t.Context(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.Exec(`INSERT INTO orders VALUES(7)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Apply(t.Context(), "draft", p, true) }()
	select {
	case err := <-done:
		t.Fatalf("apply returned before the writer committed: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("apply after writer: %v", err)
	}
	if count(t, db, `SELECT amount FROM orders`) != 7 {
		t.Fatal("concurrent insert lost")
	}
}

func TestM26DescribeRebuildMentionsDiscardedData(t *testing.T) {
	a, db := setup(t)
	two := strings.Replace(initial, `"nullable":false}]`, `"nullable":false},{"id":"note-id","name":"note","type":"TEXT","nullable":true}]`, 1)
	apply(t, a, "draft", resource(two))
	exec(t, db, `INSERT INTO orders VALUES(1,'x')`)
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(initial)}) // column note removed
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Destructive {
		t.Fatalf("plan = %+v", p)
	}
	got := a.Describe(context.Background(), "draft", p.Steps[0])
	if got != "Rebuild table orders (1 row); removed column data is discarded" {
		t.Fatalf("Describe = %q", got)
	}
}

// Issue #102: a rebuild caused by an added required column says so, and a
// rebuild without a type change does not talk about converting types.
func TestM26DescribeRebuildNamesItsCause(t *testing.T) {
	describe := func(t *testing.T, before, after string, rows string) string {
		t.Helper()
		a, db := setup(t)
		apply(t, a, "draft", resource(before))
		if rows != "" {
			exec(t, db, `INSERT INTO orders VALUES`+rows)
		}
		p, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(after)})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Steps) != 1 || p.Steps[0].Action != "rebuild_table" {
			t.Fatalf("plan = %+v", p)
		}
		return a.Describe(context.Background(), "draft", p.Steps[0])
	}
	required := strings.Replace(initial, `"nullable":false}]`, `"nullable":false},{"id":"status-id","name":"status","type":"TEXT","nullable":false}]`, 1)
	if got := describe(t, initial, required, ""); got != "Rebuild table orders to add required column status (0 rows)" {
		t.Fatalf("required column: %q", got)
	}
	both := strings.Replace(required, `"nullable":false}]`, `"nullable":false},{"id":"code-id","name":"code","type":"TEXT","nullable":false}]`, 1)
	if got := describe(t, initial, both, ""); got != "Rebuild table orders to add required columns status, code (0 rows)" {
		t.Fatalf("required columns: %q", got)
	}
	// A column name is free text: it never reads as a rebuild cause.
	tricky := strings.Replace(initial, `"nullable":false}]`, `"nullable":false},{"id":"x-id","name":"removed column data is discarded","type":"TEXT","nullable":false}]`, 1)
	if got := describe(t, initial, tricky, ""); got != "Rebuild table orders to add required column removed column data is discarded (0 rows)" {
		t.Fatalf("tricky name: %q", got)
	}
	nullable := strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1)
	if got := describe(t, initial, nullable, "(1),(2)"); got != "Rebuild table orders (2 rows)" {
		t.Fatalf("constraint change: %q", got)
	}
	retyped := strings.Replace(initial, `INTEGER`, `TEXT`, 1)
	if got := describe(t, initial, retyped, "(1)"); got != "Rebuild table orders (1 row); column values are converted to the new type" {
		t.Fatalf("type change: %q", got)
	}
}

func TestM26DescribeFallsBackToTheStepDetail(t *testing.T) {
	a, _ := setup(t)
	s := reconcile.Step{Key: "data/table.nope", Action: "drop_table", Safety: reconcile.Destructive, Detail: "Remove owned application table"}
	if got := a.Describe(context.Background(), "draft", s); got != "Remove owned application table" {
		t.Fatalf("Describe = %q", got)
	}
}
