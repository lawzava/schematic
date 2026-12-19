package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
	adapter "github.com/lawzava/schematic/reconcile/sqlite"
	_ "modernc.org/sqlite"
)

func resource(spec string) compile.Resource {
	return compile.Resource{Key: "data/table.orders-id", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(spec)}
}

const initial = `{"id":"orders-id","name":"orders","columns":[{"id":"amount-id","name":"amount","type":"INTEGER","nullable":false}],"indexes":[]}`

func setup(t *testing.T) (*adapter.Adapter, *sql.DB) {
	t.Helper()
	a, err := adapter.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path, err := a.DBPath("draft")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return a, db
}
func apply(t *testing.T, a *adapter.Adapter, env string, desired ...compile.Resource) reconcile.Plan {
	t.Helper()
	p, err := a.Plan(context.Background(), env, desired)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Apply(context.Background(), env, p, true); err != nil {
		t.Fatalf("apply %+v: %v", p, err)
	}
	return p
}
func exec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}
func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func emptyPlan(t *testing.T, a *adapter.Adapter, desired ...compile.Resource) {
	t.Helper()
	p, err := a.Plan(context.Background(), "draft", desired)
	if err != nil || len(p.Steps) != 0 {
		t.Fatalf("not idempotent: %+v %v", p, err)
	}
}

func TestM2RenameColumnKeepsData(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(1234)`)
	renamed := resource(strings.ReplaceAll(initial, `"name":"amount"`, `"name":"amount_cents"`))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{renamed})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Safe || p.Steps[0].Action != "rename_column" {
		t.Fatalf("rename = %+v", p)
	}
	if !strings.Contains(strings.Join(p.Steps[0].SQL, "\n"), `RENAME COLUMN "amount" TO "amount_cents"`) {
		t.Fatal(p)
	}
	if err = a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if got := count(t, db, `SELECT amount_cents FROM orders`); got != 1234 {
		t.Fatal(got)
	}
	emptyPlan(t, a, renamed)
}
func TestM10DropRequiresConfirmation(t *testing.T) {
	for _, env := range []string{"draft", "prod"} {
		t.Run(env, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, env, resource(initial))
			if env == "prod" {
				path, _ := a.DBPath(env)
				db.Close()
				db, _ = sql.Open("sqlite", path)
				defer db.Close()
			}
			exec(t, db, `INSERT INTO orders VALUES(7)`)
			p, err := a.Plan(context.Background(), env, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Steps) != 1 || !p.Destructive() || p.Steps[0].Safety != reconcile.Destructive {
				t.Fatal(p)
			}
			if err = a.Apply(context.Background(), env, p, false); err == nil {
				t.Fatal("destructive apply allowed")
			}
			if count(t, db, `SELECT count(*) FROM orders`) != 1 {
				t.Fatal("data changed before confirmation")
			}
			if err = a.Apply(context.Background(), env, p, true); err != nil {
				t.Fatal(err)
			}
			if count(t, db, `SELECT count(*) FROM sqlite_schema WHERE name='orders'`) != 0 {
				t.Fatal("table survived")
			}
		})
	}
}
func TestPruneOnlyOwned(t *testing.T) {
	a, db := setup(t)
	exec(t, db, `CREATE TABLE unrelated(secret TEXT); INSERT INTO unrelated VALUES('keep')`)
	apply(t, a, "draft", resource(initial))
	apply(t, a, "draft")
	if count(t, db, `SELECT count(*) FROM unrelated`) != 1 {
		t.Fatal("unowned data lost")
	}
	exec(t, db, `CREATE TABLE orders(amount INTEGER)`)
	if _, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(initial)}); err == nil {
		t.Fatal("adopted unowned table")
	}
}
func TestEnvironmentIsolationAndIdempotence(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(42)`)
	apply(t, a, "prod", resource(initial))
	p, _ := a.DBPath("prod")
	other, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if count(t, other, `SELECT count(*) FROM orders`) != 0 {
		t.Fatal("environments share data")
	}
	emptyPlan(t, a, resource(initial))
	for _, env := range []string{"../prod", "", "other"} {
		if _, err := a.Plan(context.Background(), env, nil); err == nil {
			t.Fatalf("invalid env %q", env)
		}
	}
}
func TestRebuildPreservesRows(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(19),(23)`)
	changed := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
	p := apply(t, a, "draft", changed)
	if len(p.Steps) != 1 || p.Steps[0].Action != "rebuild_table" || p.Steps[0].Safety != reconcile.Disruptive {
		t.Fatal(p)
	}
	if count(t, db, `SELECT sum(amount) FROM orders`) != 42 {
		t.Fatal("rows lost")
	}
	emptyPlan(t, a, changed)
}
func TestAddColumnsAndIndexes(t *testing.T) {
	for _, tc := range []struct {
		name, column string
		wantErr      bool
	}{
		{"nullable", `{"id":"new","name":"extra","type":"TEXT","nullable":true}`, false},
		{"default", `{"id":"new","name":"extra","type":"TEXT","nullable":false,"default":"'pending'"}`, false},
		{"required", `{"id":"new","name":"extra","type":"TEXT","nullable":false}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, "draft", resource(initial))
			exec(t, db, `INSERT INTO orders VALUES(8)`)
			spec := strings.Replace(initial, `],"indexes"`, `,`+tc.column+`],"indexes"`, 1)
			r := resource(spec)
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
			if tc.wantErr {
				if err == nil {
					t.Fatal("required column on populated table accepted")
				}
				// Issue #102: the refusal asks for a default.
				if want := "data/table.orders-id: table orders has rows, so the new column extra needs a default; set Default or turn on Nullable"; err.Error() != want {
					t.Fatalf("err = %q, want %q", err, want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Safe {
				t.Fatal(p)
			}
			// Issue #117: the plan names the column it adds.
			if p.Steps[0].Action == "add_column" && p.Steps[0].Detail != "Add column extra" {
				t.Fatalf("detail = %q", p.Steps[0].Detail)
			}
			if err = a.Apply(context.Background(), "draft", p, false); err != nil {
				t.Fatal(err)
			}
			if count(t, db, `SELECT amount FROM orders`) != 8 {
				t.Fatal("row changed")
			}
			emptyPlan(t, a, r)
		})
	}
	a, _ := setup(t)
	apply(t, a, "draft", resource(initial))
	indexed := resource(strings.Replace(initial, `"indexes":[]`, `"indexes":[{"id":"idx","name":"by_amount","unique":false,"columns":[{"id":"amount-id","name":"amount"}]}]`, 1))
	p := apply(t, a, "draft", indexed)
	if len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Safe || p.Steps[0].Action != "create_index" {
		t.Fatal(p)
	}
	emptyPlan(t, a, indexed)
	p = apply(t, a, "draft", resource(initial))
	if len(p.Steps) != 1 || p.Steps[0].Action != "drop_index" || p.Steps[0].Safety != reconcile.Safe {
		t.Fatal(p)
	}
}
func TestTypeChangeDestructiveAndRollback(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(11)`)
	changed := resource(strings.Replace(initial, `INTEGER`, `TEXT`, 1))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{changed})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive() {
		t.Fatal("conversion not classified", p)
	}
	if err = a.Apply(context.Background(), "draft", p, false); err == nil {
		t.Fatal("conversion bypassed gate")
	}
	// A later statement failure must roll back earlier DDL, rows and metadata.
	p.Steps = append(p.Steps, reconcile.Step{Key: "fail", SQL: []string{`INSERT INTO nonexistent VALUES(1)`}})
	if err = a.Apply(context.Background(), "draft", p, true); err == nil {
		t.Fatal("expected SQL failure")
	}
	if count(t, db, `SELECT amount FROM orders`) != 11 {
		t.Fatal("rollback lost row")
	}
	emptyPlan(t, a, resource(initial))
}
func TestRenameTableAndDropColumn(t *testing.T) {
	a, db := setup(t)
	two := resource(strings.Replace(initial, `],"indexes"`, `,{"id":"other","name":"other","type":"TEXT","nullable":true}],"indexes"`, 1))
	apply(t, a, "draft", two)
	exec(t, db, `INSERT INTO orders VALUES(12,'keep')`)
	renamed := resource(strings.ReplaceAll(string(two.Spec), `"name":"orders"`, `"name":"purchases"`))
	p := apply(t, a, "draft", renamed)
	if len(p.Steps) != 1 || p.Steps[0].Action != "rename_table" || p.Destructive() {
		t.Fatal(p)
	}
	dropped := resource(strings.ReplaceAll(initial, `"name":"orders"`, `"name":"purchases"`))
	p = apply(t, a, "draft", dropped)
	if !p.Destructive() || count(t, db, `SELECT amount FROM purchases`) != 12 {
		t.Fatal(p)
	}
	emptyPlan(t, a, dropped)
}
func TestCompilerGoldenAndDeterministicPlan(t *testing.T) {
	a, _ := setup(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "compile", "testdata", "week-one-draft.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g compile.ResourceGraph
	if err = json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	var desired []compile.Resource
	for _, r := range g.Resources {
		if r.Kind == "sqlite.table" {
			desired = append(desired, r)
		}
	}
	p, err := a.Plan(context.Background(), "draft", desired)
	if err != nil {
		t.Fatal(err)
	}
	desired[0], desired[1] = desired[1], desired[0]
	other, err := a.Plan(context.Background(), "draft", desired)
	if err != nil || !reflect.DeepEqual(p, other) {
		t.Fatalf("nondeterministic %v", err)
	}
	if err = a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	emptyPlan(t, a, desired...)
	observed, err := a.Observe(context.Background(), "draft")
	if err != nil || len(observed) != 2 {
		t.Fatalf("observe %v %v", observed, err)
	}
}
func TestRebuildForeignKeys(t *testing.T) {
	a, db := setup(t)
	parent := compile.Resource{Key: "data/parent", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"parent","name":"parents","columns":[{"id":"pk","name":"id","type":"INTEGER","primary":true,"nullable":false}]}`)}
	child := compile.Resource{Key: "data/child", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"child","name":"children","columns":[{"id":"fk","name":"parent_id","type":"INTEGER","nullable":false,"ref":{"tableId":"parent","columnId":"pk","name":"parents.id"}}]}`)}
	apply(t, a, "draft", parent, child)
	exec(t, db, `INSERT INTO parents VALUES(5); INSERT INTO children VALUES(5)`)
	parent.Spec = json.RawMessage(strings.Replace(string(parent.Spec), `"nullable":false`, `"nullable":true`, 1))
	apply(t, a, "draft", parent, child)
	if count(t, db, `SELECT parent_id FROM children`) != 5 {
		t.Fatal("child lost")
	}
	emptyPlan(t, a, parent, child)
	// Broken references cannot be committed even with destructive confirmation.
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{child})
	if err == nil {
		if err = a.Apply(context.Background(), "draft", p, true); err == nil {
			t.Fatal("orphan FK accepted")
		}
	}
	if count(t, db, `SELECT id FROM parents`) != 5 {
		t.Fatal("FK failure did not roll back")
	}
}
func TestObserveSchemaDrift(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `ALTER TABLE orders ADD COLUMN extra TEXT`)
	observed, err := a.Observe(context.Background(), "draft")
	if err != nil {
		t.Fatal(err)
	}
	if len(observed) != 1 || !strings.Contains(string(observed[0].Spec), `extra`) {
		t.Fatalf("schema drift hidden: %+v", observed)
	}
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(initial)})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive() {
		t.Fatal("drift data loss not gated", p)
	}
}

func TestDefaultChangesAreCaseSensitive(t *testing.T) {
	a, _ := setup(t)
	before := resource(strings.Replace(initial, `"nullable":false`, `"nullable":false,"default":"'pending'"`, 1))
	apply(t, a, "draft", before)
	after := resource(strings.Replace(string(before.Spec), "pending", "PENDING", 1))
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{after})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Action != "rebuild_table" {
		t.Fatalf("default change ignored: %+v", p)
	}
	apply(t, a, "draft", after)
	emptyPlan(t, a, after)
}
func TestRebuildRenamesReferencedTableAndColumn(t *testing.T) {
	a, db := setup(t)
	parent := compile.Resource{Key: "data/parent", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"parent","name":"parents","columns":[{"id":"pk","name":"id","type":"INTEGER","primary":true,"nullable":false}]}`)}
	child := compile.Resource{Key: "data/child", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"child","name":"children","columns":[{"id":"fk","name":"parent_id","type":"INTEGER","nullable":false,"ref":{"tableId":"parent","columnId":"pk","name":"parents.id"}}]}`)}
	apply(t, a, "draft", parent, child)
	exec(t, db, `INSERT INTO parents VALUES(9); INSERT INTO children VALUES(9)`)
	parent.Spec = json.RawMessage(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(string(parent.Spec), `"name":"parents"`, `"name":"ancestors"`), `"name":"id"`, `"name":"identifier"`), `"nullable":false`, `"nullable":true`))
	apply(t, a, "draft", parent, child)
	if count(t, db, `SELECT identifier FROM ancestors`) != 9 || count(t, db, `SELECT parent_id FROM children`) != 9 {
		t.Fatal("rows lost")
	}
	emptyPlan(t, a, parent, child)
}

func TestStalePlanCannotPruneReplacedUnownedTable(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	p, err := a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `DELETE FROM _schematic_owned; DROP TABLE orders; CREATE TABLE orders(secret TEXT); INSERT INTO orders VALUES('unowned')`)
	if err = a.Apply(context.Background(), "draft", p, true); err == nil {
		t.Fatal("stale plan pruned an unowned replacement")
	}
	if count(t, db, `SELECT count(*) FROM orders`) != 1 {
		t.Fatal("unowned replacement lost")
	}
}
func TestColumnNameSwapPreservesData(t *testing.T) {
	a, db := setup(t)
	before := resource(`{"id":"orders-id","name":"orders","columns":[{"id":"first","name":"a","type":"INTEGER","nullable":true},{"id":"second","name":"b","type":"INTEGER","nullable":true}]}`)
	apply(t, a, "draft", before)
	exec(t, db, `INSERT INTO orders VALUES(3,7)`)
	after := resource(`{"id":"orders-id","name":"orders","columns":[{"id":"first","name":"b","type":"INTEGER","nullable":true},{"id":"second","name":"a","type":"INTEGER","nullable":true}]}`)
	p := apply(t, a, "draft", after)
	if p.Destructive() || count(t, db, `SELECT a*10+b FROM orders`) != 73 {
		t.Fatal(p)
	}
	emptyPlan(t, a, after)
}

func TestRebuildPreservesRowIDs(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders(rowid,amount) VALUES(41,19),(99,23)`)
	changed := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
	apply(t, a, "draft", changed)
	if count(t, db, `SELECT sum(rowid) FROM orders`) != 140 {
		t.Fatal("rebuild changed row identities")
	}
}

func TestRenameIntoRemovedColumnName(t *testing.T) {
	a, db := setup(t)
	before := resource(`{"id":"orders-id","name":"orders","columns":[{"id":"keep","name":"amount","type":"INTEGER","nullable":true},{"id":"remove","name":"old_amount","type":"INTEGER","nullable":true}]}`)
	apply(t, a, "draft", before)
	exec(t, db, `INSERT INTO orders VALUES(17,999)`)
	after := resource(`{"id":"orders-id","name":"orders","columns":[{"id":"keep","name":"old_amount","type":"INTEGER","nullable":true}]}`)
	p := apply(t, a, "draft", after)
	if !p.Destructive() || count(t, db, `SELECT old_amount FROM orders`) != 17 {
		t.Fatal(p)
	}
	emptyPlan(t, a, after)
}
func TestDriftedDefaultIsReconciled(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `DROP TABLE orders; CREATE TABLE orders(amount INTEGER NOT NULL DEFAULT (abs(1)))`)
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(initial)})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Action != "rebuild_table" {
		t.Fatalf("unrecognized live default ignored: %+v", p)
	}
	apply(t, a, "draft", resource(initial))
	emptyPlan(t, a, resource(initial))
}

func TestPlanSurvivesAdapterRestart(t *testing.T) {
	dir := t.TempDir()
	a, err := adapter.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(initial)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var restored reconcile.Plan
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	b, err := adapter.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.Apply(context.Background(), "draft", restored, false); err != nil {
		t.Fatal(err)
	}
	emptyPlan(t, b, resource(initial))
}
func TestValidationAndQuotedIdentifiers(t *testing.T) {
	a, db := setup(t)
	for _, spec := range []string{
		`{"id":"t","name":"_schematic_owned","columns":[{"id":"c","name":"x","type":"TEXT"}]}`,
		`{"id":"t","name":"orders","columns":[{"id":"c","name":"x","type":"TEXT","default":"1); DROP TABLE unrelated; --"}]}`,
		`{"id":"t","name":"orders","columns":[{"id":"c","name":"x","type":"TEXT"},{"id":"c","name":"y","type":"TEXT"}]}`,
	} {
		if _, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(spec)}); err == nil {
			t.Fatalf("invalid input accepted: %s", spec)
		}
	}
	quoted := resource(`{"id":"orders-id","name":"order\"s","columns":[{"id":"amount-id","name":"am\"ount","type":"INTEGER","nullable":true}]}`)
	apply(t, a, "draft", quoted)
	exec(t, db, `INSERT INTO "order""s" VALUES(4)`)
	if count(t, db, `SELECT "am""ount" FROM "order""s"`) != 4 {
		t.Fatal("quoted names failed")
	}
	emptyPlan(t, a, quoted)
	if err := a.Apply(context.Background(), "prod", reconcile.Plan{Env: "draft"}, true); err == nil {
		t.Fatal("environment mismatch accepted")
	}
	if !reflect.DeepEqual(a.Kinds(), []string{"sqlite.table"}) {
		t.Fatal(a.Kinds())
	}
	for _, s := range []reconcile.Safety{reconcile.Safe, reconcile.Disruptive, reconcile.Destructive} {
		if s.String() == "unknown" {
			t.Fatal(s)
		}
	}
}
func TestRebuildRefusesUnmanagedObjects(t *testing.T) {
	for _, object := range []string{`CREATE INDEX external ON orders(amount)`, `CREATE TRIGGER external AFTER INSERT ON orders BEGIN SELECT 1; END`} {
		t.Run(object, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, "draft", resource(initial))
			exec(t, db, object)
			changed := resource(strings.Replace(initial, `"nullable":false`, `"nullable":true`, 1))
			if _, err := a.Plan(context.Background(), "draft", []compile.Resource{changed}); err == nil {
				t.Fatal("rebuild would discard unmanaged object")
			}
			emptyPlan(t, a, resource(initial))
		})
	}
}

func TestCaseOnlyTableRename(t *testing.T) {
	a, db := setup(t)
	apply(t, a, "draft", resource(initial))
	exec(t, db, `INSERT INTO orders VALUES(6)`)
	after := resource(strings.Replace(initial, `"name":"orders"`, `"name":"Orders"`, 1))
	p := apply(t, a, "draft", after)
	if p.Destructive() || count(t, db, `SELECT amount FROM Orders`) != 6 {
		t.Fatal(p)
	}
	emptyPlan(t, a, after)
}

func TestSQLKeywordsInLiteralsAreNotSchemaDrift(t *testing.T) {
	a, _ := setup(t)
	r := resource(`{"id":"orders-id","name":"orders","columns":[{"id":"amount-id","name":"amount","type":"TEXT","nullable":true,"default":"'AUTOINCREMENT CHECK COLLATE'"}]}`)
	apply(t, a, "draft", r)
	emptyPlan(t, a, r)
}

func TestRebuildChildAndParentNameSwapKeepsReferenceIdentity(t *testing.T) {
	a, db := setup(t)
	parent := compile.Resource{Key: "data/parent", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"parent","name":"parents","columns":[{"id":"p1","name":"a","type":"INTEGER","unique":true,"nullable":true},{"id":"p2","name":"b","type":"INTEGER","unique":true,"nullable":true}]}`)}
	child := compile.Resource{Key: "data/child", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"child","name":"children","columns":[{"id":"fk","name":"parent_id","type":"INTEGER","nullable":false,"ref":{"tableId":"parent","columnId":"p1"}}]}`)}
	apply(t, a, "draft", parent, child)
	exec(t, db, `INSERT INTO parents VALUES(1,2)`)
	parent.Spec = json.RawMessage(`{"id":"parent","name":"parents","columns":[{"id":"p1","name":"b","type":"INTEGER","unique":true,"nullable":true},{"id":"p2","name":"a","type":"INTEGER","unique":true,"nullable":true}]}`)
	child.Spec = json.RawMessage(strings.Replace(string(child.Spec), `"nullable":false`, `"nullable":true`, 1))
	apply(t, a, "draft", parent, child)
	var target string
	if err := db.QueryRow(`SELECT "to" FROM pragma_foreign_key_list('children')`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != "b" {
		t.Fatalf("reference follows wrong stable ID: %q", target)
	}
	emptyPlan(t, a, parent, child)
}
func TestUnknownConstraintDriftIsRejected(t *testing.T) {
	for _, ddl := range []string{
		"CREATE TABLE orders(amount INTEGER NOT NULL,\n\tCHECK(amount>0))",
		`CREATE TABLE orders(amount INTEGER NOT NULL ON CONFLICT REPLACE)`,
	} {
		t.Run(ddl, func(t *testing.T) {
			a, db := setup(t)
			apply(t, a, "draft", resource(initial))
			exec(t, db, `DROP TABLE orders`)
			exec(t, db, ddl)
			if _, err := a.Plan(context.Background(), "draft", []compile.Resource{resource(initial)}); err == nil {
				t.Fatal("unrepresentable constraint drift accepted")
			}
		})
	}
}

func TestNewChildAfterParentRenameIntoRemovedColumn(t *testing.T) {
	a, db := setup(t)
	parent := compile.Resource{Key: "data/parent", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"parent","name":"parents","columns":[{"id":"remove","name":"code","type":"INTEGER","unique":true,"nullable":true},{"id":"keep","name":"code_v2","type":"INTEGER","unique":true,"nullable":true}]}`)}
	apply(t, a, "draft", parent)
	exec(t, db, `INSERT INTO parents VALUES(100,7)`)
	parent.Spec = json.RawMessage(`{"id":"parent","name":"parents","columns":[{"id":"keep","name":"code","type":"INTEGER","unique":true,"nullable":true}]}`)
	child := compile.Resource{Key: "data/child", Kind: "sqlite.table", Owner: "data", Spec: json.RawMessage(`{"id":"child","name":"children","columns":[{"id":"fk","name":"parent_code","type":"INTEGER","nullable":true,"ref":{"tableId":"parent","columnId":"keep"}}]}`)}
	apply(t, a, "draft", parent, child)
	exec(t, db, `PRAGMA foreign_keys=ON; INSERT INTO children VALUES(7)`)
	emptyPlan(t, a, parent, child)
}

func TestMixedExpressionIndexDriftIsRejected(t *testing.T) {
	a, db := setup(t)
	indexed := resource(strings.Replace(initial, `"indexes":[]`, `"indexes":[{"id":"idx","name":"by_amount","unique":false,"columns":[{"id":"amount-id","name":"amount"}]}]`, 1))
	apply(t, a, "draft", indexed)
	var name string
	if err := db.QueryRow(`SELECT name FROM sqlite_schema WHERE type='index' AND tbl_name='orders'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `DROP INDEX "`+name+`"; CREATE INDEX "`+name+`" ON orders(amount, abs(amount))`)
	if _, err := a.Plan(context.Background(), "draft", []compile.Resource{indexed}); err == nil {
		t.Fatal("mixed expression index drift silently treated as a plain index")
	}
}
