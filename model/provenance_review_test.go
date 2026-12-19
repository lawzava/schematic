package model

import (
	"errors"
	"testing"
)

// An LLM removal of a node or edge that holds a user or agent field, on
// itself or on anything the removal takes with it, is a proposal.
func TestM3LLMCannotRemoveWhatHoldsPinnedFields(t *testing.T) {
	f := newFixture(t)
	n, c, m, e := tid(1), tid(2), tid(3), tid(4)
	_, err := f.Apply(bg, f.llmChange(0,
		NodeAdd{ID: n, Kind: "logic", Slug: "flow", Config: patch(`{"a":1}`)},
		NodeAdd{ID: c, Kind: "step", Parent: n, Slug: "s", Config: patch(`{"x":1}`)},
		NodeAdd{ID: m, Kind: "data", Slug: "db", Config: patch(`{"y":1}`)},
		EdgeConnect{ID: e, From: c, FromPort: "p", To: m, ToPort: "q", Config: patch(`{"mode":"read"}`)},
	))
	if err != nil {
		t.Fatal(err)
	}
	// A user pins a field of the child; an agent pins the edge.
	f.apply(user, 1, NodeConfigure{ID: c, Patch: patch(`{"x":2}`)})

	// Removing the parent takes the pinned child with it: rejected.
	_, err = f.Apply(bg, f.llmChange(2, NodeRemove{ID: n}))
	var pe *ProposalError
	if !errors.As(err, &pe) || !errors.Is(err, ErrPinned) {
		t.Fatalf("remove parent: %v", err)
	}
	if len(pe.Fields) != 1 || pe.Fields[0] != (FieldRef{OwnerID: c, Path: "/x", Source: SourceUser}) {
		t.Fatalf("fields = %+v", pe.Fields)
	}
	snap, _ := f.Snapshot(bg, f.project)
	if len(snap.Nodes) != 3 || len(snap.Edges) != 1 || f.head() != 2 {
		t.Fatalf("rejected removal left traces: %d nodes, head %d", len(snap.Nodes), f.head())
	}

	// An agent pins the edge: the LLM can neither disconnect it nor remove an
	// endpoint that would drop it.
	f.apply(agentA, 2, EdgeConfigure{ID: e, Patch: patch(`{"mode":"write"}`)})
	if _, err := f.Apply(bg, f.llmChange(3, EdgeDisconnect{ID: e})); !errors.Is(err, ErrPinned) {
		t.Fatalf("disconnect: %v", err)
	}
	_, err = f.Apply(bg, f.llmChange(3, NodeRemove{ID: m}))
	if !errors.As(err, &pe) || len(pe.Fields) != 1 || pe.Fields[0].OwnerID != e {
		t.Fatalf("remove endpoint: %v", err)
	}

	// Entities with only LLM fields can be removed by the LLM.
	f.apply(user, 3, FieldReset{OwnerID: e, Path: "/mode"})
	if _, err := f.Apply(bg, f.llmChange(4, EdgeDisconnect{ID: e})); err != nil {
		t.Fatalf("disconnect after reset: %v", err)
	}
	if _, err := f.Apply(bg, f.llmChange(5, NodeRemove{ID: m})); err != nil {
		t.Fatalf("remove llm-only node: %v", err)
	}
	// A user may always remove.
	f.apply(user, 6, NodeRemove{ID: n})
}

// Reset of an object path restores the subtree's provenance with its values.
func TestM3ResetRestoresSubtreeProvenance(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	_, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "orders", Config: patch(`{"db":{"engine":"sqlite"}}`)}))
	if err != nil {
		t.Fatal(err)
	}
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"db":{"engine":"postgres"}}`)})
	f.apply(user, 2, NodeConfigure{ID: n, Patch: patch(`{"db":null}`)})
	jsonEq(t, f.node(n).Config, `{}`)
	// While /db is deleted by a user, the LLM may not bring it back.
	if _, err := f.Apply(bg, f.llmChange(3, NodeConfigure{ID: n, Patch: patch(`{"db":{"engine":"mysql"}}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over deleted: %v", err)
	}

	f.apply(user, 3, FieldReset{OwnerID: n, Path: "/db"})
	jsonEq(t, f.node(n).Config, `{"db":{"engine":"postgres"}}`)
	s := f.sources(n)
	if s["/db/engine"].Source != SourceUser {
		t.Fatalf("/db/engine = %+v", s["/db/engine"])
	}
	if r := s["/db/engine"].Replaced; r == nil || string(r.Value) != `"sqlite"` || r.Source != SourceLLM {
		t.Fatalf("/db/engine replaced = %+v", r)
	}
	if _, ok := s["/db"]; ok {
		t.Fatalf("a row for /db remains: %+v", s["/db"])
	}
	// The restored user choice still binds the LLM.
	if _, err := f.Apply(bg, f.llmChange(4, NodeConfigure{ID: n, Patch: patch(`{"db":{"engine":"mysql"}}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over restored subtree: %v", err)
	}
	// And a second reset goes back to the LLM value.
	f.apply(user, 4, FieldReset{OwnerID: n, Path: "/db/engine"})
	jsonEq(t, f.node(n).Config, `{"db":{"engine":"sqlite"}}`)
	if s := f.sources(n)["/db/engine"]; s.Source != SourceLLM {
		t.Fatalf("after second reset: %+v", s)
	}
}

// Stored nulls in an initial config are values, not deletions.
func TestM3InitialNullsAreRecordedAsChoices(t *testing.T) {
	f := newFixture(t)
	n, o, e := tid(1), tid(2), tid(3)
	f.apply(user, 0,
		NodeAdd{ID: n, Kind: "data", Slug: "orders", Config: patch(`{"engine":null,"nested":{"k":null}}`)},
		NodeAdd{ID: o, Kind: "data", Slug: "other"},
		EdgeConnect{ID: e, From: n, FromPort: "p", To: o, ToPort: "q", Config: patch(`{"mode":null}`)},
	)
	jsonEq(t, f.node(n).Config, `{"engine":null,"nested":{"k":null}}`)
	for _, p := range []string{"/engine", "/nested/k"} {
		if s := f.sources(n)[p]; s.Source != SourceUser {
			t.Fatalf("%s = %+v", p, s)
		}
	}
	if s := f.sources(e)["/mode"]; s.Source != SourceUser {
		t.Fatalf("edge /mode = %+v", s)
	}
	if _, err := f.Apply(bg, f.llmChange(1, NodeConfigure{ID: n, Patch: patch(`{"engine":"pg"}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over initial null: %v", err)
	}
	if _, err := f.Apply(bg, f.llmChange(1, EdgeConfigure{ID: e, Patch: patch(`{"mode":"read"}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over initial edge null: %v", err)
	}

	// An LLM-created null is an LLM value; a user choice over it resets to null.
	p := tid(4)
	if _, err := f.Apply(bg, f.llmChange(1, NodeAdd{ID: p, Kind: "data", Slug: "p", Config: patch(`{"engine":null}`)})); err != nil {
		t.Fatal(err)
	}
	if s := f.sources(p)["/engine"]; s.Source != SourceLLM {
		t.Fatalf("llm null = %+v", s)
	}
	f.apply(user, 2, NodeConfigure{ID: p, Patch: patch(`{"engine":"pg"}`)})
	f.apply(user, 3, FieldReset{OwnerID: p, Path: "/engine"})
	jsonEq(t, f.node(p).Config, `{"engine":null}`)
	if s := f.sources(p)["/engine"]; s.Source != SourceLLM {
		t.Fatalf("after reset = %+v", s)
	}
}
