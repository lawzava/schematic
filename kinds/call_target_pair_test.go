package kinds_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/lawzava/schematic/model"
)

// wantNotPinned fails when a field of node i is still a person's choice.
func (f *graphFixture) wantNotPinned(i int, paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		if src := f.source(i, p); src.Source == model.SourceUser || src.Source == model.SourceAgent {
			f.t.Fatalf("%s of node %d is still a person's choice: %+v", p, i, src)
		}
	}
}

func (f *graphFixture) wantPinned(i int, paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		if src := f.source(i, p); src.Source != model.SourceUser {
			f.t.Fatalf("%s of node %d is not the person's choice: %+v", p, i, src)
		}
	}
}

// M3 with M6 (review F4, second round): a person overrides a reference and
// then sets it back, so the reference is the LLM's again but both fields are
// the person's choice. A reset of any of the four fields resets the field
// and its partner (target and targetId, action and actionId), even though
// the reference does not change, and the LLM may edit it again.
func TestM3RepeatedOverrideThenResetOfAStepCallReference(t *testing.T) {
	f := pairGraph(t)
	i := 10
	for _, path := range []string{"/target", "/targetId"} {
		f.llm(node(i, "step.call", 2, `{"target":"n3","action":"send"}`))
		f.ok(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"target":"n4"}`)})
		f.ok(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"target":"n3"}`)})
		f.wantPinned(i, "/target", "/targetId")
		f.ok(model.FieldReset{OwnerID: gid(i), Path: path})
		f.wantCall(i, "n3", gid(3))
		f.wantNotPinned(i, "/target", "/targetId")
		f.llm(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"target":"n4"}`)})
		f.wantCall(i, "n4", gid(4))
		i++
	}
	for _, path := range []string{"/action", "/actionId"} {
		f.llm(node(i, "step.call", 2, `{"target":"n5","action":"run"}`))
		f.ok(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"action":"other"}`)})
		f.ok(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"action":"run"}`)})
		f.wantPinned(i, "/action", "/actionId")
		f.ok(model.FieldReset{OwnerID: gid(i), Path: path})
		f.wantNotPinned(i, "/action", "/actionId")
		f.llm(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"action":"third"}`)})
		if cfg := f.callConfig(i); cfg["action"] != "third" || cfg["actionId"] != gid(8) {
			t.Fatalf("%s reset, then the LLM: config = %v", path, cfg)
		}
		i++
	}
}

// M3 with M6 (review F6): a reset of the target resets only the target
// pair. The person's choice of action stays theirs (it now runs the trigger
// of that name on the restored block), and an LLM edit of the action is a
// proposal. A reset of the action alone leaves the target pin alone. A
// reset of the target whose block lacks the person's action is refused,
// not a silent drop of the action.
func TestM3TargetResetKeepsTheActionChoice(t *testing.T) {
	f := graph(t)
	ops := []model.Op{node(2, "logic", 0, `{}`), node(5, "logic", 0, `{}`), node(15, "logic", 0, `{}`)}
	for _, tr := range []struct {
		id, parent int
		slug       string
	}{{6, 5, "run"}, {7, 5, "stop"}, {16, 15, "run"}, {17, 15, "stop"}, {18, 15, "only-b"}} {
		n := node(tr.id, "trigger.http", tr.parent, fmt.Sprintf(`{"method":"POST","path":"/%s"}`, tr.slug))
		n.Slug = tr.slug
		ops = append(ops, n)
	}
	ops = append(ops, edge(20, 2, "call", 5, "invoke", `{}`), edge(21, 2, "call", 15, "invoke", `{}`))
	f.ok(ops...)

	f.llm(node(10, "step.call", 2, `{"target":"n5","action":"run"}`))
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"action":"stop"}`)})
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"target":"n15"}`)})
	if cfg := f.callConfig(10); cfg["action"] != "stop" || cfg["actionId"] != gid(17) {
		t.Fatalf("config = %v", cfg)
	}
	f.ok(model.FieldReset{OwnerID: gid(10), Path: "/target"})
	if cfg := f.callConfig(10); cfg["target"] != "n5" || cfg["targetId"] != gid(5) || cfg["action"] != "stop" || cfg["actionId"] != gid(7) {
		t.Fatalf("after the target reset: config = %v", cfg)
	}
	f.wantNotPinned(10, "/target", "/targetId")
	f.wantPinned(10, "/action", "/actionId")
	f.proposal(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"action":"run"}`)})

	// The action alone: the target pin stays.
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"target":"n15"}`)})
	f.ok(model.FieldReset{OwnerID: gid(10), Path: "/action"})
	if cfg := f.callConfig(10); cfg["target"] != "n15" || cfg["action"] != "run" || cfg["actionId"] != gid(16) {
		t.Fatalf("after the action reset: config = %v", cfg)
	}
	f.wantPinned(10, "/target", "/targetId")
	f.wantNotPinned(10, "/action", "/actionId")

	// A target reset that would leave the person's action naming no trigger
	// of the restored block is refused.
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"action":"only-b"}`)})
	f.invalid(`which has no trigger "only-b"`, model.FieldReset{OwnerID: gid(10), Path: "/target"})
	f.wantPinned(10, "/target", "/action")
}
