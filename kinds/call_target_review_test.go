package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/lawzava/schematic/model"
)

// source is the provenance row of a field of node i, or the zero row.
func (f *graphFixture) source(i int, path string) model.FieldSource {
	f.t.Helper()
	rows, err := f.s.FieldSources(context.Background(), gid(i))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, r := range rows {
		if r.Path == path {
			return r
		}
	}
	return model.FieldSource{}
}

// proposal applies ops as the LLM and wants a proposal that changes nothing.
func (f *graphFixture) proposal(ops ...model.Op) {
	f.t.Helper()
	before, err := f.s.SemanticHash(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	var pe *model.ProposalError
	if err := f.apply(model.ActorLLM, ops...); !errors.As(err, &pe) {
		f.t.Fatalf("got %v, want a proposal", err)
	}
	if after, err := f.s.SemanticHash(context.Background(), f.project); err != nil || after != before {
		f.t.Fatalf("a proposal changed the graph: %s -> %s (%v)", before, after, err)
	}
}

// M3 with M6 (review F1): target and targetId are one reference, and so are
// action and actionId. An LLM write of only the ID changes what a person's
// pinned target (action) names, so it is a proposal and nothing changes. A
// write that only refreshes the name of the same block after a rename is
// not a change of the person's choice: it is applied, and the person's
// provenance row of target stays as it was.
func TestM3StepCallTargetIDWriteRespectsPins(t *testing.T) {
	f := graph(t)
	run, other := node(6, "trigger.http", 5, `{"method":"POST","path":"/run"}`), node(7, "trigger.http", 5, `{"method":"POST","path":"/other"}`)
	run.Slug, other.Slug = "run", "other"
	f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), node(3, "data", 0, m6Archive), node(5, "logic", 0, `{}`), run, other,
		edge(20, 2, "data-api", 1, "data-api", `{}`), edge(21, 2, "data-api", 3, "data-api", `{}`), edge(22, 2, "call", 5, "invoke", `{}`))
	// The person writes both steps: target and action are pinned.
	f.ok(node(10, "step.call", 2, `{"target":"n1","action":"list","table":"orders"}`), node(11, "step.call", 2, `{"target":"n5","action":"run"}`))
	if src := f.source(10, "/target"); src.Source != model.SourceUser {
		t.Fatalf("/target source = %+v", src)
	}

	f.proposal(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"` + gid(3) + `","table":"archive"}`)})
	f.wantCall(10, "n1", gid(1))
	f.proposal(model.NodeConfigure{ID: gid(11), Patch: json.RawMessage(`{"actionId":"` + gid(7) + `"}`)})
	if cfg := f.callConfig(11); cfg["action"] != "run" || cfg["actionId"] != gid(6) {
		t.Fatalf("config = %v", cfg)
	}

	// A rename, then an LLM write of another field: the stored name follows
	// the same block, and the person's row of target is kept.
	row := f.source(10, "/target")
	f.ok(model.NodeRename{ID: gid(1), Slug: "shop"}, model.NodeRename{ID: gid(6), Slug: "start"})
	if err := f.apply(model.ActorLLM, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"input":{"limit":5}}`)},
		model.NodeConfigure{ID: gid(11), Patch: json.RawMessage(`{"input":{"x":1}}`)}); err != nil {
		t.Fatal(err)
	}
	f.wantCall(10, "shop", gid(1))
	if cfg := f.callConfig(11); cfg["action"] != "start" || cfg["actionId"] != gid(6) {
		t.Fatalf("config = %v", cfg)
	}
	if got := f.source(10, "/target"); got.Source != model.SourceUser || got.OpID != row.OpID {
		t.Fatalf("/target source = %+v, want %+v", got, row)
	}
	if got := f.source(11, "/action"); got.Source != model.SourceUser {
		t.Fatalf("/action source = %+v", got)
	}

	// The person may change the reference by ID: the name follows, and the
	// pair is recorded as the person's write.
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"` + gid(3) + `","table":"archive"}`)})
	f.wantCall(10, "n3", gid(3))
	if got := f.source(10, "/target"); got.Source != model.SourceUser || got.OpID == row.OpID {
		t.Fatalf("/target source after the person's ID write = %+v", got)
	}
}

// M6 (review F2): a write that points a step at another block is checked
// against that block, also when its names stay the same. In one change the
// called block is renamed, a new unconnected block takes its slug and its
// trigger's slug, and the step is pointed at it by ID: refused.
func TestM6RedirectedStepCallIsChecked(t *testing.T) {
	f := graph(t)
	run := node(6, "trigger.http", 5, `{"method":"POST","path":"/run"}`)
	run.Slug = "run"
	shop := node(5, "logic", 0, `{}`)
	shop.Slug = "shop"
	f.ok(node(2, "logic", 0, `{}`), shop, run, edge(22, 2, "call", 5, "invoke", `{}`))
	f.ok(node(10, "step.call", 2, `{"target":"shop","action":"run"}`))

	impostor, trigger := node(7, "logic", 0, `{}`), node(8, "trigger.http", 7, `{"method":"POST","path":"/run"}`)
	impostor.Slug, trigger.Slug = "shop", "run"
	f.invalid(`logic block "n2" has no call edge to it`,
		model.NodeRename{ID: gid(5), Slug: "store"}, impostor, trigger,
		model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"` + gid(7) + `"}`)})

	// The simpler cases. A block without an edge:
	f.ok(node(7, "logic", 0, `{}`), node(8, "trigger.http", 7, `{"method":"POST","path":"/run"}`))
	f.invalid(`logic block "n2" has no call edge to it`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"` + gid(7) + `"}`)})
	// A block of a kind a step does not call:
	f.ok(node(9, "users", 0, `{}`))
	f.invalid(`a users block`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"` + gid(9) + `"}`)})
	// A node that is not a block, and an unknown ID: an ID written alone
	// must name a block.
	f.invalid(`/targetId: "`+gid(6)+`" names no block`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"` + gid(6) + `"}`)})
	f.invalid(`/targetId: "nope" names no block`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"targetId":"nope"}`)})
	// An unknown ID next to a written target: the target decides, and it
	// has no edge.
	f.invalid(`logic block "n2" has no call edge to it`, model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"target":"n7","targetId":"nope"}`)})
	f.wantCall(10, "shop", gid(5))
}

// M6 (review F3): a step created with only targetId (or only actionId) keeps
// the ID and gets the name, also where an implicit call would be ambiguous
// or would pick another block or trigger.
func TestM6StepCallCreatedWithOnlyIDs(t *testing.T) {
	f := graph(t)
	run, other := node(6, "trigger.http", 5, `{"method":"POST","path":"/run"}`), node(7, "trigger.http", 5, `{"method":"POST","path":"/other"}`)
	run.Slug, other.Slug = "run", "other"
	f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`), node(3, "data", 0, m6Archive), node(5, "logic", 0, `{}`), run, other,
		edge(20, 2, "data-api", 1, "data-api", `{}`), edge(21, 2, "data-api", 3, "data-api", `{}`), edge(22, 2, "call", 5, "invoke", `{}`))
	f.ok(node(10, "step.call", 2, `{"targetId":"`+gid(3)+`","action":"list","table":"archive"}`))
	f.wantCall(10, "n3", gid(3))
	f.ok(node(11, "step.call", 2, `{"target":"n5","actionId":"`+gid(7)+`"}`))
	if cfg := f.callConfig(11); cfg["action"] != "other" || cfg["actionId"] != gid(7) || cfg["targetId"] != gid(5) {
		t.Fatalf("config = %v", cfg)
	}
	f.ok(node(12, "step.call", 2, `{"targetId":"`+gid(5)+`","actionId":"`+gid(6)+`"}`))
	if cfg := f.callConfig(12); cfg["target"] != "n5" || cfg["action"] != "run" || cfg["actionId"] != gid(6) {
		t.Fatalf("config = %v", cfg)
	}
	// An ID written alone that names no trigger of the callee is refused.
	f.invalid(`/actionId: "`+gid(1)+`" names no trigger of logic block "n5"`, node(13, "step.call", 2, `{"target":"n5","actionId":"`+gid(1)+`"}`))
}
