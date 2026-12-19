package kinds_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

const m6Data = `{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-id","name":"id","type":"text"}]},{"id":"t-customers","name":"customers","columns":[{"id":"c-cid","name":"id","type":"text"}]}]}`
const m6Email = `{"preset":"email","from":"app@example.test","credentials":{"apiKey":"MAIL_KEY"}}`

// M6 (issue #115): edges are permissions, so a step.call that names a block
// its logic block has no edge to is refused when it is written, with the edge
// to add. A data call must also be granted its table and, for a write, the
// mode. The step and its edge in one change pass: the check reads the final
// graph of the change.
func TestM6StepCallWithoutEdgeRefusedAtEditTime(t *testing.T) {
	f := graph(t)
	run := node(6, "trigger.http", 5, `{"method":"POST","path":"/run"}`)
	run.Slug = "run"
	f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), node(3, "integration", 0, m6Email), node(5, "logic", 0, `{}`), run)

	f.invalid(`node `+gid(10)+` /target: Step "n10" calls block "n1", but logic block "n2" has no data-api edge to it. Connect n2's data-api port to n1's data-api port first (or in the same change).`,
		node(10, "step.call", 2, `{"target":"n1","action":"list","table":"orders"}`))
	f.invalid(`/target: Step "n11" calls block "n3", but logic block "n2" has no outbound edge to it. Connect n2's outbound port to n3's outbound port first`,
		node(11, "step.call", 2, `{"target":"n3","action":"send","input":{"to":"a@example.test"}}`))
	f.invalid(`/target: Step "n12" calls block "n5", but logic block "n2" has no call edge to it. Connect n2's call port to n5's invoke port first`,
		node(12, "step.call", 2, `{"target":"`+gid(5)+`","action":"run"}`))
	f.invalid(`/target: Step "n13" calls "nope", which is not a block that logic block "n2" is connected to.`,
		node(13, "step.call", 2, `{"target":"nope"}`))

	// The step and the edge in one change pass.
	f.ok(edge(20, 2, "data-api", 1, "data-api", `{"tables":["orders"],"mode":"read"}`), node(10, "step.call", 2, `{"target":"n1","action":"list","table":"orders"}`))
	// The edge grants the table and the mode, as the Data API enforces.
	f.invalid(`/table: Step "n14" uses table "customers", but the data-api edge from n2 to n1 grants only orders. Add customers to the edge's tables.`,
		node(14, "step.call", 2, `{"target":"n1","action":"list","table":"customers"}`))
	f.invalid(`/action: Step "n15" writes table "orders" (create), but the data-api edge from n2 to n1 grants read only. Set the edge's mode to readwrite.`,
		node(15, "step.call", 2, `{"target":"n1","action":"create","table":"orders"}`))
	f.invalid(`/table: Step "n16" uses table "orderz", which data block "n1" does not have.`,
		node(16, "step.call", 2, `{"target":"n1","action":"list","table":"orderz"}`))
	// Widening the edge in the same change makes the write pass.
	f.ok(model.EdgeConfigure{ID: gid(20), Patch: json.RawMessage(`{"mode":"readwrite"}`)}, node(15, "step.call", 2, `{"target":"n1","action":"create","table":"orders"}`))

	// Removing or narrowing an edge a step needs is refused as well.
	f.invalid(`/target: This change breaks step "n10" of logic block "n2": Step "n10" calls block "n1", but logic block "n2" has no data-api edge to it. Change or remove the step first, or in the same change.`,
		model.EdgeDisconnect{ID: gid(20)})
	f.invalid(`/action: This change breaks step "n15" of logic block "n2": Step "n15" writes table "orders" (create), but the data-api edge from n2 to n1 grants read only.`,
		model.EdgeConfigure{ID: gid(20), Patch: json.RawMessage(`{"mode":"read"}`)})
	// Removing the block a step calls is refused the same way.
	f.invalid(`This change breaks step "n10" of logic block "n2": Step "n10" calls "n1", which is not a block that logic block "n2" is connected to.`,
		model.NodeRemove{ID: gid(1)})
	// ... unless the steps go in the same change.
	f.ok(model.NodeRemove{ID: gid(15)}, model.EdgeConfigure{ID: gid(20), Patch: json.RawMessage(`{"mode":"read"}`)})

	// A step with nothing set, in a logic block with no edge it could
	// resolve through, is unfinished: nothing to check yet.
	f.ok(node(30, "logic", 0, `{}`), node(31, "step.call", 30, `{}`))
	// Edges to the integration and the other logic block make their calls pass.
	f.ok(edge(21, 2, "outbound", 3, "outbound", `{}`), node(11, "step.call", 2, `{"target":"n3","action":"send"}`))
	f.ok(edge(22, 2, "call", 5, "invoke", `{}`), node(12, "step.call", 2, `{"target":"`+gid(5)+`","action":"run"}`))
	// Renaming a called block keeps the edge, so it is not refused here, and
	// edits after it are not blocked by the step that names the old slug.
	f.ok(model.NodeRename{ID: gid(1), Slug: "shop"})
	f.ok(model.NodeConfigure{ID: gid(2), Patch: json.RawMessage(`{"retries":1}`)})
}

// M6 (issue #115): a model stored before the check keeps loading, and edits
// that leave a stored step's call as it was stay allowed. A changed call is
// checked again.
func TestM6StoredStepWithoutEdgeStillLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.db")
	raw, err := model.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := raw.CreateProject(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	seed := model.Change{ProjectID: p.ID, IdempotencyKey: "seed", Actor: model.Actor{Type: model.ActorUser},
		Ops: []model.Op{node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), node(3, "step.call", 2, `{"target":"n1","action":"list","table":"orders"}`)}}
	if _, err := raw.Apply(context.Background(), seed); err != nil {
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
	if snap, err := s.Snapshot(context.Background(), p.ID); err != nil || len(snap.Nodes) != 3 {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	f := &graphFixture{t: t, s: s, project: p.ID, rev: 1, seq: 1}
	f.ok(model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"input":{"limit":5}}`)})
	f.ok(model.NodeRename{ID: gid(3), Slug: "load"})
	f.ok(node(4, "logic", 0, `{}`))
	f.invalid(`/target: Step "load" calls block "n1", but logic block "n2" has no data-api edge to it.`,
		model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"table":"customers"}`)})
}

// Review F2 of issue #115: a call without a target goes through the logic
// block's only matching edge, as the runtime resolves it (internal/calllink),
// so it is checked the same way: reachability, table and mode, when it is
// written and when an edge under it changes. A step with neither a target nor
// an action is a placeholder still being written and is not checked.
func TestM6ImplicitTargetCallChecked(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), node(3, "integration", 0, m6Email))
	// No edge at all.
	f.invalid(`/target: Step "n10" has no target, and logic block "n2" has no data-api edge to call through. Set target to a connected block, or connect one first.`,
		node(10, "step.call", 2, `{"port":"data-api","action":"list","table":"orders"}`))
	f.ok(edge(20, 2, "data-api", 1, "data-api", `{"tables":["orders"],"mode":"read"}`))
	// Add: the only edge is read-only.
	f.invalid(`/action: Step "n10" writes table "orders" (create), but the data-api edge from n2 to n1 grants read only.`,
		node(10, "step.call", 2, `{"port":"data-api","action":"create","table":"orders"}`))
	f.invalid(`/table: Step "n10" uses table "customers", but the data-api edge from n2 to n1 grants only orders.`,
		node(10, "step.call", 2, `{"action":"list","table":"customers"}`))
	f.ok(node(10, "step.call", 2, `{"action":"list","table":"orders"}`))
	// Configure the step into a write: refused.
	f.invalid(`/action: Step "n10" writes table "orders" (create)`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"action":"create"}`)})
	// Narrow or remove the edge under it: refused.
	f.invalid(`/action: This change breaks step "n10" of logic block "n2": Step "n10" reads table "orders" (list), but the data-api edge from n2 to n1 grants write only.`,
		model.EdgeConfigure{ID: gid(20), Patch: json.RawMessage(`{"mode":"write"}`)})
	f.invalid(`/target: This change breaks step "n10" of logic block "n2": Step "n10" has no target, and logic block "n2" has no edge to call through.`,
		model.EdgeDisconnect{ID: gid(20)})
	// A second edge makes a call without a port or target ambiguous, which
	// the runtime refuses.
	f.invalid(`/target: This change breaks step "n10" of logic block "n2": Step "n10" has no target, and logic block "n2" has several edges it could call through (n1, n3).`,
		edge(21, 2, "outbound", 3, "outbound", `{}`))
	// With its port set, the call stays unambiguous.
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"port":"data-api"}`)}, edge(21, 2, "outbound", 3, "outbound", `{}`))
	// With several candidate edges and no target the runtime cannot choose,
	// whatever else is set.
	f.invalid(`/target: Step "n11" has no target, and logic block "n2" has several edges it could call through (n1, n3).`,
		node(11, "step.call", 2, `{}`))
	// Unfinished: nothing set and no edge to resolve through.
	f.ok(node(40, "logic", 0, `{}`), node(41, "step.call", 40, `{}`))
	// Anything set makes it a call, refused while it reaches nothing.
	f.invalid(`/target: Step "n42" has no target, and logic block "n40" has no edge to call through.`,
		node(42, "step.call", 40, `{"table":"items"}`))
}

// Review F4 of issue #115: a call the runtime can resolve is protected, also
// when it sets neither target nor action. {"port":"call"} goes through the
// only call edge, and an empty action runs the callee's only trigger, so
// removing that edge or the callee is refused. The rule is the runtime's
// (internal/calllink), not a guess from which fields are empty.
func TestM6ImplicitLogicCallProtected(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "logic", 0, `{}`), node(2, "logic", 0, `{}`), node(3, "trigger.http", 2, `{"method":"GET","path":"/run"}`))
	f.ok(edge(10, 1, "call", 2, "invoke", `{}`), node(4, "step.call", 1, `{"port":"call"}`))
	f.invalid(`/target: This change breaks step "n4" of logic block "n1": Step "n4" has no target, and logic block "n1" has no call edge to call through.`,
		model.EdgeDisconnect{ID: gid(10)})
	f.invalid(`/target: This change breaks step "n4" of logic block "n1"`, model.NodeRemove{ID: gid(2)})

	// Nothing set at all: the only edge is the call, so the step is a call.
	f.ok(node(6, "logic", 0, `{}`), node(7, "logic", 0, `{}`), node(8, "trigger.http", 7, `{"method":"GET","path":"/go"}`))
	f.ok(edge(11, 6, "call", 7, "invoke", `{}`), node(9, "step.call", 6, `{}`))
	f.invalid(`/target: This change breaks step "n9" of logic block "n6": Step "n9" has no target, and logic block "n6" has no edge to call through.`,
		model.NodeRemove{ID: gid(7)})
	f.invalid(`This change breaks step "n9" of logic block "n6"`, model.EdgeDisconnect{ID: gid(11)})

	// Removing the step with its edge passes, and a new call that sets its
	// port but has no edge to go through is refused.
	f.ok(model.NodeRemove{ID: gid(4)}, model.EdgeDisconnect{ID: gid(10)})
	f.invalid(`/target: Step "n12" has no target, and logic block "n1" has no call edge to call through.`,
		node(12, "step.call", 1, `{"port":"call"}`))
}
