package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// postChange posts a change of ops (JSON) over the HTTP API, as the canvas
// does, and returns the status and body.
func (e *draftEnv) postChange(key, ops string) (int, string) {
	e.t.Helper()
	body := fmt.Sprintf(`{"baseRevision":%d,"idempotencyKey":%q,"actor":{"type":"user","session":"tab"},"ops":[%s]}`, e.head(), key, ops)
	resp, err := http.Post(e.ui.URL+"/api/projects/"+e.app.project+"/changes", "application/json", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Issue #126 item 1, end to end: a second data block with a table name that
// another block has is refused over the HTTP API with both names in the
// message, nothing is written, and the draft stays applied.
func TestTableNameClashRefusedOverHTTP(t *testing.T) {
	e := newDraftEnv(t)
	e.apply(model.NodeAdd{Kind: "data", Slug: "walk-shop", Config: tablesConfig(`{"id":"t-customers","name":"customers","columns":[{"id":"c-name","name":"name","type":"text","nullable":true}]}`)})
	e.draftApplied()
	head := e.head()
	code, body := e.postChange("clash", `{"type":"node.add","args":{"kind":"data","slug":"crm","config":{"tables":[{"id":"t-crm","name":"Customers","columns":[{"id":"c-crm","name":"id","type":"text","nullable":true}]}]}}}`)
	if code != http.StatusBadRequest || !strings.Contains(body, `/tables/0/name: Table name \"Customers\" is already used by data block \"walk-shop\". Table names are shared by all data blocks of a project: choose another name.`) {
		t.Fatalf("clashing table = %d %s", code, body)
	}
	if e.head() != head {
		t.Fatal("a refused change was written")
	}
	if st := e.app.draft.loop.Status(); st.State != "applied" {
		t.Fatalf("draft = %+v, want applied", st)
	}
}

// Issue #126 item 1: a model that already has a clash (a restore of a
// snapshot from before the check) fails only the two blocks that clash, each
// saying why; another data block's new table still applies, the rest of the
// draft publishes, and the applied table keeps its rows.
func TestLegacyTableNameClashFailsOnlyItsBlocks(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "walk-shop", Config: tablesConfig(`{"id":"t-customers","name":"customers","columns":[{"id":"c-name","name":"name","type":"text","nullable":true}]}`)},
		model.NodeAdd{Kind: "data", Slug: "crm", Config: tablesConfig(`{"id":"t-contacts","name":"contacts","columns":[{"id":"c-id","name":"id","type":"text","nullable":true}]}`)},
		model.NodeAdd{Kind: "data", Slug: "stock", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("<h1>up</h1>"))},
	)
	shop, crm, stock := res.IDs[0], res.IDs[1], res.IDs[2]
	e.draftApplied()
	if _, err := e.draftDB().Exec(`INSERT INTO customers (name) VALUES ('kept')`); err != nil {
		t.Fatal(err)
	}
	next := e.nextID
	e = e.restoreEdited(func(snap *model.Snapshot) {
		for i, n := range snap.Nodes {
			switch n.ID {
			case crm:
				snap.Nodes[i].Config = tablesConfig(`{"id":"t-contacts","name":"contacts","columns":[{"id":"c-id","name":"id","type":"text","nullable":true}]}`, `{"id":"t-crm-customers","name":"Customers","columns":[{"id":"c-cid","name":"id","type":"text","nullable":true}]}`)
			case stock:
				snap.Nodes[i].Config = tablesConfig(ordersTable, `{"id":"t-items","name":"items","columns":[{"id":"c-sku","name":"sku","type":"text","nullable":true}]}`)
			default:
				continue
			}
			// The snapshot holds normalized configs, as the registry writes them.
			cfg, err := kinds.NewValidator(kinds.New()).ValidateNode(snap.Nodes[i], nil)
			if err != nil {
				t.Fatal(err)
			}
			snap.Nodes[i].Config = cfg
		}
	})
	e.nextID = next // the restarted server keeps the change log
	e.waitFor("the clash to fail its blocks", 10*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "failed" && st.Revision == e.head() && len(e.columns("items")) == 1
	})
	for _, b := range e.app.draft.loop.Status().Blocks {
		switch b.ID {
		case shop, crm:
			if b.State != "failed" || !strings.Contains(b.Message, `is used by more than one data block. Table names are shared by all data blocks of a project: rename the table in one of them.`) || strings.Contains(b.Message, "/table.") {
				t.Errorf("block %s = %s %q", b.ID, b.State, b.Message)
			}
		case stock:
			if b.State != "applied" {
				t.Errorf("stock = %s %q, want applied", b.State, b.Message)
			}
		}
	}
	// The publish skips only the clashing tables: the site of the restarted
	// server is served.
	if code, body, _ := e.get(e.apps + "/draft/web/"); code != 200 || !strings.Contains(body, "<h1>up</h1>") {
		t.Fatalf("site = %d %q", code, body)
	}
	var n int
	if err := e.draftDB().QueryRow(`SELECT count(*) FROM customers`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("customers rows = %d, %v", n, err)
	}
	// Renaming one of them clears the clash.
	e.apply(model.NodeConfigure{ID: crm, Patch: tablesConfig(`{"id":"t-contacts","name":"contacts","columns":[{"id":"c-id","name":"id","type":"text","nullable":true}]}`, `{"id":"t-crm-customers","name":"people","columns":[{"id":"c-cid","name":"id","type":"text","nullable":true}]}`)})
	e.draftApplied()
	if len(e.columns("people")) != 1 {
		t.Fatal("the renamed table was not created")
	}
}
