package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// tablesConfig is a data config with one text column per table, named
// tables[i] with the stable ID "t-<prefix>-<i>".
func tablesConfig(prefix string, names ...string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		id := "t-" + prefix + "-" + string(rune('a'+i))
		parts[i] = `{"id":"` + id + `","name":` + jsonString(name) + `,"columns":[{"id":"c-` + id + `","name":"id","type":"text"}]}`
	}
	return `{"tables":[` + strings.Join(parts, ",") + `]}`
}

// storedOps seeds a model with ops through a store without the kind
// validator, as a model stored before a check was added.
func storedOps(t *testing.T, ops ...model.Op) *graphFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model.db")
	raw, err := model.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := raw.CreateProject(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Apply(context.Background(), model.Change{ProjectID: p.ID, IdempotencyKey: "seed", Actor: model.Actor{Type: model.ActorUser}, Ops: ops}); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := model.Open(path, model.WithValidator(kinds.NewValidator(kinds.New())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &graphFixture{t: t, s: s, project: p.ID, rev: 1, seq: 1}
}

// Issue #126 item 1: every data block's tables live in one SQLite file per
// environment (decision #32), so a table name is unique in the project, by
// SQLite's ASCII case folding. A clash is refused when it is written, with
// the block that has the name.
func TestTableNamesUniqueInTheProject(t *testing.T) {
	f := graph(t)
	shop := node(1, "data", 0, tablesConfig("shop", "customers", "orders"))
	shop.Slug = "walk-shop"
	f.ok(shop)
	const clash = `Table name "Customers" is already used by data block "walk-shop". Table names are shared by all data blocks of a project: choose another name.`
	f.invalid(`node `+gid(2)+` /tables/0/name: `+clash, node(2, "data", 0, tablesConfig("crm", "Customers")))
	// Two new blocks with the same name in one change.
	a, b := node(3, "data", 0, tablesConfig("a", "leads")), node(4, "data", 0, tablesConfig("b", "LEADS"))
	f.invalid(`/tables/0/name: Table name "LEADS" is already used by data block "n3".`, a, b)
	// Within one block the same rule holds.
	f.invalid(`/tables/2/name: Table name "orders" is already used by another table of data block "walk-shop".`,
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(tablesConfig("shop", "customers", "Orders", "orders"))})
	// A table ID another block uses is refused too: the plan keys tables by
	// ID across the project.
	f.invalid(`node `+gid(7)+` /tables/0/id: Table ID "t-shop-a" is already used by a table of data block "walk-shop". Table IDs are shared by all data blocks of a project: choose another ID.`,
		node(7, "data", 0, tablesConfig("shop", "visitors")))
	// SQLite folds ASCII only: these are two names.
	f.ok(node(5, "data", 0, tablesConfig("u", "ÉTÉ")), node(6, "data", 0, tablesConfig("v", "été")))
	// A free name passes; a rename to a taken name is refused.
	f.ok(node(2, "data", 0, tablesConfig("crm", "contacts")))
	f.invalid(`node `+gid(2)+` /tables/0/name: Table name "orders" is already used by data block "walk-shop".`,
		model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(tablesConfig("crm", "orders"))})
	// Renaming the other table away in the same change frees the name.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(tablesConfig("shop", "customers", "purchases"))},
		model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(tablesConfig("crm", "orders"))})
	// Swapping two names in one change leaves the final graph unique.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(tablesConfig("shop", "orders", "purchases"))},
		model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(tablesConfig("crm", "customers"))})
}

// Issue #126 item 1: a model stored with a clash keeps loading, and edits
// that do not write a clashing name stay allowed. The draft refuses the
// clashing tables when it plans (reconcile/sqlite).
func TestStoredTableNameClashStillLoads(t *testing.T) {
	f := storedOps(t, node(1, "data", 0, tablesConfig("a", "customers")), node(2, "data", 0, tablesConfig("b", "customers")), node(3, "logic", 0, `{}`))
	f.ok(model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"retries":1}`)})
	f.ok(model.NodeRename{ID: gid(2), Slug: "crm"})
	// An edit of the clashing block that keeps its names passes.
	f.ok(model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(strings.Replace(tablesConfig("b", "customers"), `"type":"text"`, `"type":"text","nullable":true`, 1))})
	// A new clash is refused.
	f.invalid(`/tables/1/name: Table name "Customers" is already used by data block "n1".`,
		model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(tablesConfig("b", "customers", "Customers"))})
	// Renaming one of them away clears the clash.
	f.ok(model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(tablesConfig("b", "contacts"))})
}

// Issue #126 item 1: a restore stands on its own graph, like the M6 check: a
// snapshot taken before this check may hold a clash, and the draft's plan
// refuses the clashing tables.
func TestM8RestoreWithTableNameClashLoads(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, tablesConfig("a", "customers")), node(2, "data", 0, tablesConfig("b", "contacts")))
	ch := model.Change{ProjectID: f.project, BaseRevision: f.rev, IdempotencyKey: "restore", Actor: model.Actor{Type: model.ActorUser},
		Ops: []model.Op{model.NodeReplaceConfig{ID: gid(2), Config: json.RawMessage(tablesConfig("b", "customers"))}}}
	_, err := f.s.ApplyReplacement(context.Background(), ch, "not-the-hash")
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "semantic hash") {
		t.Fatalf("a restore with a clash: got %v, want only the deliberately wrong hash refused", err)
	}
}
