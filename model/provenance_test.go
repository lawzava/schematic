package model

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func patch(s string) json.RawMessage { return json.RawMessage(s) }

// llmChange builds an LLM change with a rationale.
func (f *fixture) llmChange(base int64, ops ...Op) Change {
	c := f.change(llm, base, ops...)
	c.Rationale = "sane default for this task"
	return c
}

// TestM3UserAndAgentChoicesSurviveTheLLM is oracle M3.
func TestM3UserAndAgentChoicesSurviveTheLLM(t *testing.T) {
	f := newFixture(t)
	n := tid(1)

	// The LLM places a block with defaults and a rationale.
	_, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "orders",
		Config: patch(`{"engine":"sqlite","size":1,"index":true}`)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/engine", "/size", "/index"} {
		s := f.sources(n)[p]
		if s.Source != SourceLLM || s.Rationale != "sane default for this task" || s.Replaced != nil {
			t.Fatalf("%s provenance = %+v", p, s)
		}
	}

	// A user pins /size, an agent pins /engine.
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"size":5}`)})
	f.apply(agentA, 2, NodeConfigure{ID: n, Patch: patch(`{"engine":"postgres"}`)})
	if s := f.sources(n)["/size"]; s.Source != SourceUser || s.Replaced == nil || !s.Replaced.Present || s.Replaced.Source != SourceLLM {
		t.Fatalf("/size = %+v %+v", s, s.Replaced)
	}
	if s := f.sources(n)["/engine"]; s.Source != SourceAgent {
		t.Fatalf("/engine = %+v", s)
	}
	head, hash := f.head(), f.hash()
	opRows := countRows(t, f, `SELECT COUNT(*) FROM op`)

	// The LLM tries to change each pinned field: both are rejected as proposals.
	for _, tc := range []struct {
		patch string
		path  string
		src   Source
	}{
		{`{"size":9}`, "/size", SourceUser},
		{`{"engine":"mysql"}`, "/engine", SourceAgent},
	} {
		_, err := f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(tc.patch)}))
		var pe *ProposalError
		if !errors.Is(err, ErrPinned) || !errors.As(err, &pe) {
			t.Fatalf("%s: err = %v, want a ProposalError", tc.patch, err)
		}
		if len(pe.Fields) != 1 || pe.Fields[0] != (FieldRef{OwnerID: n, Path: tc.path, Source: tc.src}) {
			t.Fatalf("%s: fields = %+v", tc.patch, pe.Fields)
		}
		if len(pe.Change.Ops) != 1 || pe.Change.Actor != llm {
			t.Fatalf("proposal does not carry the change: %+v", pe.Change)
		}
	}
	// A change that mixes an allowed field with a pinned one is rejected whole.
	_, err = f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(`{"index":false,"size":9}`)}))
	if !errors.Is(err, ErrPinned) {
		t.Fatalf("mixed: %v", err)
	}
	// Replacing or deleting an ancestor of a pinned field is also a change to it.
	_, err = f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(`{"size":null}`)}))
	if !errors.Is(err, ErrPinned) {
		t.Fatalf("delete: %v", err)
	}

	// Fields unchanged, nothing logged, no revision.
	jsonEq(t, f.node(n).Config, `{"engine":"postgres","size":5,"index":true}`)
	if f.head() != head || f.hash() != hash || countRows(t, f, `SELECT COUNT(*) FROM op`) != opRows {
		t.Fatal("a rejected proposal left traces")
	}
	if s := f.sources(n)["/size"]; s.Source != SourceUser {
		t.Fatalf("/size source = %s", s.Source)
	}

	// The LLM may still change what it owns.
	_, err = f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(`{"index":false}`)}))
	if err != nil {
		t.Fatalf("llm over llm field: %v", err)
	}
	head = f.head()

	// A person accepts a proposal: the same ops, as a user, recorded as user.
	_, err = f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(`{"size":9}`)}))
	var pe *ProposalError
	if !errors.As(err, &pe) {
		t.Fatal("expected a proposal")
	}
	if _, err := f.Apply(bg, pe.Change.AsActor(user, "accept-1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	jsonEq(t, f.node(n).Config, `{"engine":"postgres","size":9,"index":false}`)
	if s := f.sources(n)["/size"]; s.Source != SourceUser {
		t.Fatalf("accepted source = %s", s.Source)
	}
	// Even after acceptance, the displaced LLM value is what reset restores.
	if s := f.sources(n)["/size"]; s.Replaced == nil || string(s.Replaced.Value) != "1" {
		t.Fatalf("replaced = %+v", s.Replaced)
	}
}

func TestM3AgentOverwritesAnotherSessionOnlyWithAFreshBase(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{"engine":"sqlite"}`)
	f.apply(agentA, 1, NodeConfigure{ID: n, Patch: patch(`{"engine":"postgres"}`)}) // rev 2, session-a

	// Session B read the model at revision 1, before A's change: rejected.
	_, err := f.Apply(bg, f.change(agentB, 1, NodeConfigure{ID: n, Patch: patch(`{"engine":"mysql"}`)}))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	jsonEq(t, f.node(n).Config, `{"engine":"postgres"}`)

	// With a fresh base it is a normal change and goes through, attributed to B.
	f.apply(agentB, 2, NodeConfigure{ID: n, Patch: patch(`{"engine":"mysql"}`)})
	jsonEq(t, f.node(n).Config, `{"engine":"mysql"}`)
	s := f.sources(n)["/engine"]
	if s.Source != SourceAgent {
		t.Fatalf("source = %s", s.Source)
	}
	recs, _ := f.Timeline(bg, f.project, 0, 100)
	var found bool
	for _, r := range recs {
		if r.ID == s.OpID {
			found = true
			if r.Actor != agentB {
				t.Fatalf("source op actor = %+v", r.Actor)
			}
		}
	}
	if !found {
		t.Fatal("field source points at no op")
	}
	// And the LLM still cannot touch it.
	if _, err := f.Apply(bg, f.llmChange(3, NodeConfigure{ID: n, Patch: patch(`{"engine":"x"}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over agent: %v", err)
	}
}

func TestM3ResetRestoresTheReplacedValue(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	_, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "orders", Config: patch(`{"size":1,"db":{"engine":"sqlite"}}`)}))
	if err != nil {
		t.Fatal(err)
	}
	// User overrides, then an agent overrides the user: reset still goes back
	// to the LLM default, not to the user's value.
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"size":5}`)})
	f.apply(agentA, 2, NodeConfigure{ID: n, Patch: patch(`{"size":7}`)})
	s := f.sources(n)["/size"]
	if s.Source != SourceAgent || s.Replaced == nil || string(s.Replaced.Value) != "1" || s.Replaced.Source != SourceLLM {
		t.Fatalf("after two overrides: %+v %+v", s, s.Replaced)
	}

	f.apply(user, 3, FieldReset{OwnerID: n, Path: "/size"})
	jsonEq(t, f.node(n).Config, `{"size":1,"db":{"engine":"sqlite"}}`)
	s = f.sources(n)["/size"]
	if s.Source != SourceLLM || s.Rationale != "sane default for this task" || s.Replaced != nil {
		t.Fatalf("after reset: %+v", s)
	}
	// Now the LLM may change it again.
	if _, err := f.Apply(bg, f.llmChange(4, NodeConfigure{ID: n, Patch: patch(`{"size":2}`)})); err != nil {
		t.Fatalf("llm after reset: %v", err)
	}

	// A user-added field that did not exist is removed by reset.
	f.apply(user, 5, NodeConfigure{ID: n, Patch: patch(`{"extra":{"a":1}}`)})
	f.apply(user, 6, FieldReset{OwnerID: n, Path: "/extra/a"})
	jsonEq(t, f.node(n).Config, `{"size":2,"db":{"engine":"sqlite"},"extra":{}}`)
	if _, ok := f.sources(n)["/extra/a"]; ok {
		t.Fatal("source row of a removed field remains")
	}

	// A user deleting an LLM default is a pinned choice; reset brings it back.
	f.apply(user, 7, NodeConfigure{ID: n, Patch: patch(`{"db":{"engine":null}}`)})
	jsonEq(t, f.node(n).Config, `{"size":2,"db":{},"extra":{}}`)
	if _, err := f.Apply(bg, f.llmChange(8, NodeConfigure{ID: n, Patch: patch(`{"db":{"engine":"mysql"}}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm re-adding a deleted field: %v", err)
	}
	f.apply(user, 8, FieldReset{OwnerID: n, Path: "/db/engine"})
	jsonEq(t, f.node(n).Config, `{"size":2,"db":{"engine":"sqlite"},"extra":{}}`)
}

func TestM3ResetRules(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.addBlock(user, n, "orders", `{"size":1}`)
	f.apply(agentA, 1, NodeConfigure{ID: n, Patch: patch(`{"big":true}`)})

	// Nothing to reset on a field without a user or agent choice.
	if _, err := f.Apply(bg, f.change(user, 2, FieldReset{OwnerID: n, Path: "/nope"})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown field: %v", err)
	}
	// The LLM cannot reset a pinned field: it is a proposal.
	_, err := f.Apply(bg, f.llmChange(2, FieldReset{OwnerID: n, Path: "/big"}))
	if !errors.Is(err, ErrPinned) {
		t.Fatalf("llm reset: %v", err)
	}
	if _, err := f.Apply(bg, f.change(user, 2, FieldReset{OwnerID: tid(50), Path: "/big"})); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown owner: %v", err)
	}
	// Reset is a normal change: stale bases conflict on that field.
	f.apply(agentB, 2, NodeConfigure{ID: n, Patch: patch(`{"big":false}`)})
	if _, err := f.Apply(bg, f.change(user, 2, FieldReset{OwnerID: n, Path: "/big"})); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale reset: %v", err)
	}
	f.apply(user, 3, FieldReset{OwnerID: n, Path: "/big"})
	jsonEq(t, f.node(n).Config, `{"size":1}`)
}

func TestProvenanceForNodeAddSystemAndEdges(t *testing.T) {
	f := newFixture(t)
	a, b, e := tid(1), tid(2), tid(3)
	f.apply(agentA, 0,
		NodeAdd{ID: a, Kind: "logic", Slug: "flow", Config: patch(`{"x":{"y":1}}`)},
		NodeAdd{ID: b, Kind: "data", Slug: "db"},
		EdgeConnect{ID: e, From: a, FromPort: "p", To: b, ToPort: "q", Config: patch(`{"mode":"read"}`)},
	)
	if s := f.sources(a)["/x/y"]; s.Source != SourceAgent {
		t.Fatalf("node add provenance = %+v", s)
	}
	if s := f.sources(e)["/mode"]; s.Source != SourceAgent {
		t.Fatalf("edge provenance = %+v", s)
	}
	// The LLM cannot overwrite an agent's edge config either.
	if _, err := f.Apply(bg, f.llmChange(1, EdgeConfigure{ID: e, Patch: patch(`{"mode":"write"}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over agent edge: %v", err)
	}
	f.apply(user, 1, EdgeConfigure{ID: e, Patch: patch(`{"mode":"write","tables":["orders"]}`)})
	jsonEq(t, mustRaw(t, f, `SELECT config FROM edge WHERE id = ?`, e), `{"mode":"write","tables":["orders"]}`)
	f.apply(user, 2, FieldReset{OwnerID: e, Path: "/mode"})
	// The agent's own choice displaced nothing, so reset removes the field.
	jsonEq(t, mustRaw(t, f, `SELECT config FROM edge WHERE id = ?`, e), `{"tables":["orders"]}`)
	if _, ok := f.sources(e)["/mode"]; ok {
		t.Fatal("source row of a reset field remains")
	}

	// A system actor records defaults, which anyone may overwrite.
	sys := Actor{Type: ActorSystem, ID: "registry"}
	f.apply(sys, 3, NodeConfigure{ID: b, Patch: patch(`{"z":1}`)})
	if s := f.sources(b)["/z"]; s.Source != SourceDefault {
		t.Fatalf("system provenance = %+v", s)
	}
	if _, err := f.Apply(bg, f.llmChange(4, NodeConfigure{ID: b, Patch: patch(`{"z":2}`)})); err != nil {
		t.Fatalf("llm over default: %v", err)
	}

	// Removing a node removes its provenance.
	f.apply(user, 5, NodeRemove{ID: a})
	if len(f.sources(a)) != 0 || len(f.sources(e)) != 0 {
		t.Fatal("provenance of removed entities remains")
	}
	// Source rows sort by path for stable reads.
	paths := []string{}
	for p := range f.sources(b) {
		paths = append(paths, p)
	}
	if !slices.Equal(paths, []string{"/z"}) {
		t.Fatalf("paths = %v", paths)
	}
}

func mustRaw(t *testing.T, f *fixture, q string, args ...any) json.RawMessage {
	t.Helper()
	var s string
	if err := f.db.QueryRow(q, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(s)
}
