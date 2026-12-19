package kinds_test

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/model"
)

const actionHTTP = `{"preset":"http-api","baseURL":"https://api.example.test"}`

// Issue #126 item 3 (M6): a step.call's action must be one its target has:
// the action of the integration's preset (internal/calllink, which the
// runtime shares), a data action, or a trigger of the called logic block.
// It is refused when it is written, and so is a change under the step that
// makes its action wrong. A step without an action is still being written.
func TestM6StepCallActionMatchesItsTarget(t *testing.T) {
	f := graph(t)
	integration := node(3, "integration", 0, actionHTTP)
	integration.Slug = "integration"
	f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), integration, node(5, "logic", 0, `{}`),
		node(6, "trigger.http", 5, `{"method":"POST","path":"/run"}`), node(7, "trigger.schedule", 5, `{"cron":"0 3 * * *"}`))
	f.ok(edge(20, 2, "data-api", 1, "data-api", `{"mode":"readwrite"}`), edge(21, 2, "outbound", 3, "outbound", `{}`), edge(22, 2, "call", 5, "invoke", `{}`))

	send := node(10, "step.call", 2, `{"target":"integration","action":"send"}`)
	send.Slug = "send-report"
	f.invalid(`node `+gid(10)+` /action: Step "send-report" uses action "send", but integration "integration" is an http-api integration, which supports request. Use request, or set the integration's preset to email.`, send)
	send.Config = json.RawMessage(`{"target":"integration","action":"request"}`)
	f.ok(send)
	// Changing the preset under the step is refused, naming the step.
	f.invalid(`/action: This change breaks step "send-report" of logic block "n2": Step "send-report" uses action "request", but integration "integration" is an email integration, which supports send. Change or remove the step first, or in the same change.`,
		model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"preset":"email","from":"app@example.test"}`)})
	// ... unless the step changes with it.
	f.ok(model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"preset":"email","from":"app@example.test"}`)},
		model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"action":"send"}`)})

	// Data: one of the data actions.
	f.invalid(`/action: Step "n11" uses action "insert", which a data block does not have. Use list, get, create, update or delete.`,
		node(11, "step.call", 2, `{"target":"n1","action":"insert","table":"orders"}`))
	f.ok(node(11, "step.call", 2, `{"target":"n1","action":"create","table":"orders"}`))

	// Logic: a named trigger must exist; an empty action needs one trigger.
	f.invalid(`/action: Step "n12" runs trigger "go" of logic block "n5", which has no trigger "go". Set action to n6 or n7.`,
		node(12, "step.call", 2, `{"target":"n5","action":"go"}`))
	f.invalid(`/action: Step "n12" names no trigger, and logic block "n5" has several (n6, n7). Set action to one of them.`,
		node(12, "step.call", 2, `{"target":"n5"}`))
	f.ok(node(12, "step.call", 2, `{"target":"n5","action":"n6"}`))
	// The trigger by ID works too, and a rename of the trigger the step names
	// by slug is not refused (the same rule as a rename of the called block).
	f.ok(node(13, "step.call", 2, `{"target":"n5","action":"`+gid(7)+`"}`))
	f.ok(model.NodeRename{ID: gid(6), Slug: "start"})
	// Removing the trigger a step runs is refused.
	f.invalid(`/action: This change breaks step "n13" of logic block "n2": Step "n13" runs trigger "`+gid(7)+`" of logic block "n5", which has no trigger "`+gid(7)+`".`,
		model.NodeRemove{ID: gid(7)})
	// A callee with no trigger: add one first.
	f.ok(node(30, "logic", 0, `{}`), edge(23, 2, "call", 30, "invoke", `{}`))
	f.invalid(`/action: Step "n14" runs logic block "n30", which has no trigger. Add a trigger to n30 first (or in the same change).`,
		node(14, "step.call", 2, `{"target":"n30"}`))
	f.ok(node(31, "trigger.http", 30, `{"method":"GET","path":"/"}`), node(14, "step.call", 2, `{"target":"n30"}`))
	// A second trigger makes the empty action ambiguous: refused under the step.
	f.invalid(`/action: This change breaks step "n14" of logic block "n2": Step "n14" names no trigger, and logic block "n30" has several (n31, n32).`,
		node(32, "trigger.http", 30, `{"method":"GET","path":"/two"}`))

	// A step that sets no action yet is still being written.
	f.ok(node(15, "step.call", 2, `{"target":"integration"}`), node(16, "step.call", 2, `{"target":"n1","table":"orders"}`))
}

// Issue #126 item 3: a model stored with a wrong action keeps loading and
// its other edits pass; a restore is not checked (the runtime refuses the
// call when it runs).
func TestM6StoredWrongActionStillLoads(t *testing.T) {
	f := storedOps(t, node(2, "logic", 0, `{}`), node(3, "integration", 0, actionHTTP),
		edge(21, 2, "outbound", 3, "outbound", `{}`), node(10, "step.call", 2, `{"target":"n3","action":"send"}`))
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"input":{"path":"/x"}}`)})
	f.ok(model.NodeConfigure{ID: gid(3), Patch: json.RawMessage(`{"baseURL":"https://other.example.test"}`)})
	f.invalid(`/action: Step "n10" uses action "sned"`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"action":"sned"}`)})
}
