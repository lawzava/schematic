package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/lawzava/schematic/model"
)

// pairGraph has logic block n2 with outbound edges to email integrations n3,
// n4 and n9, and a call edge to logic block n5 with triggers run (n6), other
// (n7) and third (n8).
func pairGraph(t *testing.T) *graphFixture {
	f := graph(t)
	triggers := []model.NodeAdd{}
	for i, slug := range map[int]string{6: "run", 7: "other", 8: "third"} {
		tr := node(i, "trigger.http", 5, fmt.Sprintf(`{"method":"POST","path":"/%s"}`, slug))
		tr.Slug = slug
		triggers = append(triggers, tr)
	}
	ops := []model.Op{node(2, "logic", 0, `{}`), node(3, "integration", 0, m6Email), node(4, "integration", 0, m6Email), node(9, "integration", 0, m6Email), node(5, "logic", 0, `{}`)}
	for _, tr := range triggers {
		ops = append(ops, tr)
	}
	ops = append(ops, edge(20, 2, "outbound", 3, "outbound", `{}`), edge(21, 2, "outbound", 4, "outbound", `{}`), edge(23, 2, "outbound", 9, "outbound", `{}`), edge(22, 2, "call", 5, "invoke", `{}`))
	f.ok(ops...)
	return f
}

func (f *graphFixture) llm(ops ...model.Op) {
	f.t.Helper()
	if err := f.apply(model.ActorLLM, ops...); err != nil {
		f.t.Fatalf("llm: %v", err)
	}
}

// M3 with M6 (review F4): a reset of one field of a name and ID pair resets
// the reference: the other field's value and its provenance come back too,
// so the LLM may change the reference again, as after any reset. This holds
// for target and for action, and for a reset of the ID field itself.
func TestM3ResetOfAStepCallReferenceResetsItsPair(t *testing.T) {
	f := pairGraph(t)
	reset := func(i int, path string) {
		f.t.Helper()
		f.ok(model.FieldReset{OwnerID: gid(i), Path: path})
	}
	// target, reset by name.
	f.llm(node(10, "step.call", 2, `{"target":"n3","action":"send"}`))
	f.ok(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"target":"n4"}`)})
	reset(10, "/target")
	f.wantCall(10, "n3", gid(3))
	for _, p := range []string{"/target", "/targetId"} {
		if src := f.source(10, p); src.Source == model.SourceUser {
			t.Fatalf("%s is still the person's choice after the reset: %+v", p, src)
		}
	}
	f.llm(model.NodeConfigure{ID: gid(10), Patch: json.RawMessage(`{"target":"n4"}`)})
	f.wantCall(10, "n4", gid(4))

	// target, reset by ID.
	f.llm(node(11, "step.call", 2, `{"target":"n3","action":"send"}`))
	f.ok(model.NodeConfigure{ID: gid(11), Patch: json.RawMessage(`{"target":"n4"}`)})
	reset(11, "/targetId")
	f.wantCall(11, "n3", gid(3))
	if src := f.source(11, "/target"); src.Source != model.SourceLLM {
		t.Fatalf("/target after the reset of /targetId: %+v", src)
	}
	f.llm(model.NodeConfigure{ID: gid(11), Patch: json.RawMessage(`{"target":"n4"}`)})
	f.wantCall(11, "n4", gid(4))

	// action, by name and by ID.
	for i, path := range map[int]string{12: "/action", 13: "/actionId"} {
		f.llm(node(i, "step.call", 2, `{"target":"n5","action":"run"}`))
		f.ok(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"action":"other"}`)})
		reset(i, path)
		if cfg := f.callConfig(i); cfg["action"] != "run" || cfg["actionId"] != gid(6) {
			t.Fatalf("%s reset: config = %v", path, cfg)
		}
		f.llm(model.NodeConfigure{ID: gid(i), Patch: json.RawMessage(`{"action":"third"}`)})
		if cfg := f.callConfig(i); cfg["action"] != "third" || cfg["actionId"] != gid(8) {
			t.Fatalf("%s reset, then the LLM: config = %v", path, cfg)
		}
	}
}

// M3 with M6 (review F5): the fields a write changes through its pair take
// part in the conflict check. A proposal from revision R that points a step
// at another block by ID, accepted after a person changed the step's target
// by name, is a conflict, not an overwrite of the newer choice; the same for
// action.
func TestM3StaleStepCallProposalConflictsAcrossThePair(t *testing.T) {
	f := pairGraph(t)
	f.ok(node(10, "step.call", 2, `{"target":"n3","action":"send"}`), node(11, "step.call", 2, `{"target":"n5","action":"run"}`))
	for _, c := range []struct {
		step          int
		proposal, now string
	}{
		{10, `{"targetId":"` + gid(4) + `"}`, `{"target":"n9"}`},
		{11, `{"actionId":"` + gid(7) + `"}`, `{"action":"third"}`},
	} {
		base := f.rev
		f.proposal(model.NodeConfigure{ID: gid(c.step), Patch: json.RawMessage(c.proposal)})
		f.ok(model.NodeConfigure{ID: gid(c.step), Patch: json.RawMessage(c.now)})
		before := f.nodeConfig(c.step)
		f.seq++
		_, err := f.s.Apply(context.Background(), model.Change{ProjectID: f.project, BaseRevision: base, IdempotencyKey: fmt.Sprint(f.seq),
			Actor: model.Actor{Type: model.ActorUser, Session: "test"}, Ops: []model.Op{model.NodeConfigure{ID: gid(c.step), Patch: json.RawMessage(c.proposal)}}})
		var ce *model.ConflictError
		if !errors.As(err, &ce) {
			t.Fatalf("accepting the stale proposal %s = %v, want a conflict", c.proposal, err)
		}
		if after := f.nodeConfig(c.step); after != before {
			t.Fatalf("config changed: %s -> %s", before, after)
		}
	}
}
