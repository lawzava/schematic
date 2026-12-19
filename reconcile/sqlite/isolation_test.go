package sqlite_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

func owned(owner, id, name, columns string) compile.Resource {
	return compile.Resource{Key: owner + "/table." + id, Kind: "sqlite.table", Owner: owner,
		Spec: []byte(`{"id":"` + id + `","name":"` + name + `","columns":[` + columns + `],"indexes":[]}`)}
}

const idColumn = `{"id":"c-id","name":"id","type":"TEXT","nullable":true}`
const noteColumn = `{"id":"c-note","name":"note","type":"TEXT","nullable":true}`

// planIsolated plans desired and wants a ResourceErrors with exactly the keys
// in fail, each message containing its text, and no key or owner ID in it.
func planIsolated(t *testing.T, a reconcile.Adapter, desired []compile.Resource, fail map[string]string) reconcile.Plan {
	t.Helper()
	p, err := a.Plan(context.Background(), "draft", desired)
	var re reconcile.ResourceErrors
	if !errors.As(err, &re) {
		t.Fatalf("plan error = %v, want ResourceErrors", err)
	}
	if len(re) != len(fail) {
		t.Fatalf("failed = %v, want keys of %v", re, fail)
	}
	for key, text := range fail {
		got := re[key]
		if got == nil || !strings.Contains(got.Error(), text) {
			t.Fatalf("%s: %v, want %q", key, got, text)
		}
		if strings.Contains(got.Error(), "/table.") {
			t.Fatalf("%s: message %q names a resource key", key, got)
		}
	}
	return p
}

// Issue #126 item 1: a table name used by two data blocks fails those two
// blocks only. What they applied before stays, with its rows; every other
// block plans and applies.
func TestTableNameClashFailsOnlyItsBlocks(t *testing.T) {
	a, db := setup(t)
	shop := owned("shop", "t-cust", "customers", idColumn)
	other := owned("other", "t-items", "items", idColumn)
	apply(t, a, "draft", shop, other)
	exec(t, db, `INSERT INTO customers VALUES('kept')`)

	crm := owned("crm", "t-crm", "Customers", idColumn)
	otherChanged := owned("other", "t-items", "items", idColumn+","+noteColumn)
	const clash = `Table name "customers" is used by more than one data block. Table names are shared by all data blocks of a project: rename the table in one of them.`
	p := planIsolated(t, a, []compile.Resource{shop, crm, otherChanged}, map[string]string{
		"shop/table.t-cust": clash, "crm/table.t-crm": strings.Replace(clash, `"customers"`, `"Customers"`, 1)})
	if len(p.Steps) != 1 || p.Steps[0].Key != "other/table.t-items" || p.Steps[0].Action != "add_column" {
		t.Fatalf("steps = %+v, want only the other block's add_column", p.Steps)
	}
	if err := a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT count(*) FROM customers`) != 1 || count(t, db, `SELECT count(*) FROM pragma_table_info('items') WHERE name='note'`) != 1 {
		t.Fatal("the clash dropped the applied table, or the other block did not apply")
	}
	// The same clash with a table ID used by two blocks.
	dupID := owned("crm", "t-cust", "contacts", idColumn)
	planIsolated(t, a, []compile.Resource{shop, dupID, otherChanged}, map[string]string{
		"shop/table.t-cust": `Table ID "t-cust" is used by more than one data block.`, "crm/table.t-cust": `Table ID "t-cust" is used by more than one data block.`})
}

// Issue #126 minor: a refusal of one table fails its block only, and its
// message has no resource key (the loop shows it on the block). The block's
// other tables wait with it, so it never applies half of its tables.
func TestTableRefusalFailsOnlyItsBlock(t *testing.T) {
	a, db := setup(t)
	shop := owned("shop", "t-cust", "customers", idColumn)
	orders := owned("shop", "t-orders", "orders", idColumn)
	other := owned("other", "t-items", "items", idColumn)
	apply(t, a, "draft", shop, orders, other)
	exec(t, db, `INSERT INTO customers VALUES('kept')`)

	required := owned("shop", "t-cust", "customers", idColumn+`,{"id":"c-phone","name":"phone","type":"TEXT","nullable":false}`)
	ordersChanged := owned("shop", "t-orders", "orders", idColumn+","+noteColumn)
	otherChanged := owned("other", "t-items", "items", idColumn+","+noteColumn)
	p := planIsolated(t, a, []compile.Resource{required, ordersChanged, otherChanged}, map[string]string{
		"shop/table.t-cust": "table customers has rows, so the new column phone needs a default; set Default or turn on Nullable"})
	if len(p.Steps) != 1 || p.Steps[0].Key != "other/table.t-items" {
		t.Fatalf("steps = %+v, want only the other block's step", p.Steps)
	}
	// A block that is dropped while another block fails is still dropped:
	// the failure holds only the failing block.
	p = planIsolated(t, a, []compile.Resource{required, ordersChanged}, map[string]string{
		"shop/table.t-cust": "needs a default"})
	if len(p.Steps) != 1 || p.Steps[0].Key != "other/table.t-items" || p.Steps[0].Action != "drop_table" {
		t.Fatalf("steps = %+v, want only the other block's drop", p.Steps)
	}
	// A table of a failed block that the model removed is kept with it.
	p = planIsolated(t, a, []compile.Resource{required, other}, map[string]string{"shop/table.t-cust": "needs a default"})
	if len(p.Steps) != 0 {
		t.Fatalf("steps = %+v, want none: the failed block keeps its tables", p.Steps)
	}
}

// Review F2 of issue #126: a table the plan refuses for its details (here a
// stored default that is no SQL literal, from a restore that kinds does not
// normalize) still takes part in the name and ID checks. Both clashing
// blocks stay as they are, the applied one included; an unrelated block
// applies.
func TestRefusedTableStillClashes(t *testing.T) {
	a, db := setup(t)
	shop := owned("shop", "t-cust", "customers", idColumn)
	other := owned("other", "t-items", "items", idColumn)
	apply(t, a, "draft", shop, other)
	exec(t, db, `INSERT INTO customers VALUES('kept')`)

	shopChanged := owned("shop", "t-cust", "customers", idColumn+","+noteColumn)
	crm := owned("crm", "t-crm", "Customers", idColumn+`,{"id":"c-s","name":"status","type":"TEXT","nullable":true,"default":"unknown"}`)
	sameID := owned("crm2", "t-cust", "people", `{"id":"c-x","name":"x","type":"TEXT","nullable":true,"default":"x');--"}`)
	otherChanged := owned("other", "t-items", "items", idColumn+","+noteColumn)
	p := planIsolated(t, a, []compile.Resource{shopChanged, crm, sameID, otherChanged}, map[string]string{
		"shop/table.t-cust": `Table name "customers" is used by more than one data block.`,
		"crm/table.t-crm":   `Table name "Customers" is used by more than one data block.`,
		"crm2/table.t-cust": `Table ID "t-cust" is used by more than one data block.`,
	})
	if len(p.Steps) != 1 || p.Steps[0].Key != "other/table.t-items" {
		t.Fatalf("steps = %+v, want only the other block's step", p.Steps)
	}
	if err := a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT count(*) FROM pragma_table_info('customers') WHERE name='note'`) != 0 || count(t, db, `SELECT count(*) FROM customers`) != 1 {
		t.Fatal("the applied clashing table changed")
	}
	if count(t, db, `SELECT count(*) FROM sqlite_schema WHERE name IN ('Customers','people')`) != 0 {
		t.Fatal("a refused table was created")
	}
	if count(t, db, `SELECT count(*) FROM pragma_table_info('items') WHERE name='note'`) != 1 {
		t.Fatal("the unrelated block did not apply")
	}
}
