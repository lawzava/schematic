package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// Review F1 of issue #113: an incomplete block never keeps a grant alive.
// Authorization is never broader than the current model: a change that
// narrows or removes a grant while a table is still being written takes
// effect when its pass applies, through the apps listener.

const authzItems = `{"id":"t-items","name":"items","columns":[{"id":"c-label","name":"label","type":"text","nullable":true}]}`
const authzCustomers = `{"id":"t-customers","name":"customers"}` // no column yet: incomplete

// authzEnv is a data block with orders and items and a frontend "web"
// connected to it by a data-api edge with the given config.
func authzEnv(t *testing.T, edgeConfig string) (e *draftEnv, data, web, edge string) {
	t.Helper()
	e = newDraftEnv(t)
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable, authzItems)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("<h1>web</h1>"))},
	)
	data, web = res.IDs[0], res.IDs[1]
	edge = e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(edgeConfig)}).IDs[0]
	e.draftApplied()
	return e, data, web, edge
}

// waitIncomplete waits for the pass of the head to finish as incomplete.
func (e *draftEnv) waitIncomplete() {
	e.t.Helper()
	e.waitFor("an incomplete pass of the head", 10*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "incomplete" && st.Revision == e.head()
	})
}

func TestM26IncompleteModeNarrowingDeniesWrites(t *testing.T) {
	e, data, _, edge := authzEnv(t, `{"mode":"readwrite"}`)
	b := newBrowser(t)
	orders := e.apps + "/draft/web/data/tables/orders"
	if code, body, _ := b.do("POST", orders, `{"amount":1}`, "Origin", e.apps); code != 201 {
		t.Fatalf("write before = %d %s", code, body)
	}
	e.apply(
		model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, authzItems, authzCustomers)},
		model.EdgeConfigure{ID: edge, Patch: json.RawMessage(`{"mode":"read"}`)},
	)
	e.waitIncomplete()
	if code, body, _ := b.do("POST", orders, `{"amount":2}`, "Origin", e.apps); code != 403 {
		t.Fatalf("write after the edge was narrowed to read = %d %s, want 403", code, body)
	}
	if code, _, _ := b.do("GET", orders, ""); code != 200 {
		t.Fatalf("read after = %d, want 200", code)
	}
}

func TestM26IncompleteTableGrantRemovalDenies(t *testing.T) {
	e, data, _, edge := authzEnv(t, `{"mode":"readwrite"}`)
	orders := e.apps + "/draft/web/data/tables/orders"
	if code, _, _ := e.get(orders); code != 200 {
		t.Fatalf("read before = %d", code)
	}
	// The new grant names items and the new table, not orders.
	e.apply(
		model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, authzItems, authzCustomers)},
		model.EdgeConfigure{ID: edge, Patch: json.RawMessage(`{"tables":["items","customers"]}`)},
	)
	e.waitIncomplete()
	if code, body, _ := e.get(orders); code != 403 {
		t.Fatalf("read of a table the edge no longer grants = %d %s, want 403", code, body)
	}
	if code, body, _ := e.get(e.apps + "/draft/web/data/tables/items"); code != 200 {
		t.Fatalf("read of a granted table = %d %s", code, body)
	}
}

func TestM26IncompleteEdgeDisconnectDenies(t *testing.T) {
	e, data, _, edge := authzEnv(t, `{"mode":"readwrite"}`)
	orders := e.apps + "/draft/web/data/tables/orders"
	e.apply(
		model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, authzItems, authzCustomers)},
		model.EdgeDisconnect{ID: edge},
	)
	e.waitIncomplete()
	if code, body, _ := e.get(orders); code != 403 {
		t.Fatalf("read after the edge was removed = %d %s, want 403", code, body)
	}
}

func TestM26IncompleteIdentityEdgeRemovalUnbinds(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(
		model.NodeAdd{Kind: "users", Slug: "users"},
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("<h1>web</h1>"))},
	)
	users, data, web := res.IDs[0], res.IDs[1], res.IDs[2]
	identity := e.apply(model.EdgeConnect{From: web, FromPort: "identity", To: users, ToPort: "identity"}).IDs[0]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api"})
	e.draftApplied()
	me := e.apps + "/draft/web/auth/me"
	if code, _, _ := e.get(me); code != 401 {
		t.Fatalf("auth route while bound = %d, want 401", code)
	}
	e.apply(
		model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, authzCustomers)},
		model.EdgeDisconnect{ID: identity},
	)
	e.waitIncomplete()
	if code, body, _ := e.get(me); code != 404 {
		t.Fatalf("auth route after the identity edge was removed = %d %s, want 404", code, body)
	}
}

// A logic block whose data-api edge grants every table waits for nothing
// now: its policy is the current one, restricted to the complete tables. Its
// Go code step writes through the data host function; once the edge is
// narrowed to read in the same change that adds a table without a column,
// the write is denied. No earlier version of the block or its grant runs on.
func TestM26IncompleteLogicUsesTheCurrentGrant(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "logic", Slug: "api"},
	)
	data, api := res.IDs[0], res.IDs[1]
	edge := e.apply(model.EdgeConnect{From: api, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)}).IDs[0]
	const src = "package main\n\nimport (\n\t\"encoding/json\"\n\n\t\"github.com/lawzava/schematic/sdk/schematic\"\n)\n\nfunc Run(ctx schematic.Ctx, in map[string]any) (json.RawMessage, error) {\n\treturn ctx.Data(\"create\", \"orders\", map[string]any{\"values\": map[string]any{\"amount\": 7}})\n}\n"
	cfg, _ := json.Marshal(map[string]string{"language": "go", "source": src})
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	hook := node("trigger.http", "add", `{"method":"POST","path":"/add"}`)
	run := node("step.code", "write", string(cfg))
	reply := node("step.respond", "reply", `{}`)
	e.apply(
		model.EdgeConnect{From: run, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: run, ToPort: "out"},
	)
	e.draftApplied()
	e.waitFor("the code step to build", 120*time.Second, func() bool {
		st := e.app.draft.logic.CodeStatus(api)
		return len(st) == 1 && st[0].State == "ready"
	})
	count := func() int {
		var n int
		if err := e.draftDB().QueryRow(`SELECT count(*) FROM orders`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if code, body := e.post(e.apps+"/draft/api/add", `{}`); code != 200 || count() != 1 {
		t.Fatalf("write before = %d %s, rows %d", code, body, count())
	}
	e.apply(
		model.NodeConfigure{ID: data, Patch: tablesConfig(ordersTable, authzCustomers)},
		model.EdgeConfigure{ID: edge, Patch: json.RawMessage(`{"mode":"read"}`)},
	)
	e.waitIncomplete()
	code, body := e.post(e.apps+"/draft/api/add", `{}`)
	if code == 200 || count() != 1 {
		t.Fatalf("write after the edge was narrowed to read = %d %s, rows %d; want refused", code, body, count())
	}
}
