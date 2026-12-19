package promote

import (
	"testing"

	"github.com/lawzava/schematic/reconcile"
)

// A step on the same resource as a skipped destructive step may depend on it
// (a rebuild after a column change), so it waits too; unrelated steps apply.
func TestRestorableHoldsStepsThatDependOnASkippedDestructiveStep(t *testing.T) {
	steps := []reconcile.Step{
		{Key: "n1/table.orders", Action: "alter_column", Safety: reconcile.Destructive},
		{Key: "n1/table.orders", Action: "rebuild_table", Safety: reconcile.Disruptive},
		{Key: "n1/table.orders/index.by_day", Action: "create_index", Safety: reconcile.Safe},
		{Key: "n1/table.customers", Action: "create_table", Safety: reconcile.Safe},
	}
	kept, held := restorable(steps)
	if len(kept) != 1 || kept[0].Key != "n1/table.customers" {
		t.Fatalf("kept = %+v", kept)
	}
	if len(held) != 3 {
		t.Fatalf("held = %+v", held)
	}
}
