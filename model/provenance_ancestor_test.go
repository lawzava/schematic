package model

import (
	"errors"
	"testing"
)

// A pinned scalar at /a binds writes below it.
func TestM3PinnedAncestorBlocksTheLLM(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	if _, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "x", Config: patch(`{"a":1}`)})); err != nil {
		t.Fatal(err)
	}
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"a":2}`)})
	head, hash := f.head(), f.hash()
	_, err := f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(`{"a":{"b":1}}`)}))
	var pe *ProposalError
	if !errors.As(err, &pe) || !errors.Is(err, ErrPinned) || pe.Fields[0].Path != "/a" {
		t.Fatalf("err = %v", err)
	}
	if f.head() != head || f.hash() != hash {
		t.Fatal("rejected proposal left traces")
	}
}

// A user or agent write below a pinned or LLM-sourced /a keeps /a restorable.
func TestM3WriteBelowAScalarKeepsItRestorable(t *testing.T) {
	n := tid(1)

	// Pinned ancestor: the user's row stays, an agent refines below it.
	f := newFixture(t)
	if _, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "x", Config: patch(`{"a":1}`)})); err != nil {
		t.Fatal(err)
	}
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"a":2}`)})
	f.apply(agentA, 2, NodeConfigure{ID: n, Patch: patch(`{"a":{"b":3}}`)})
	jsonEq(t, f.node(n).Config, `{"a":{"b":3}}`)
	s := f.sources(n)
	if s["/a"].Source != SourceUser || s["/a/b"].Source != SourceAgent {
		t.Fatalf("sources = %+v", s)
	}
	if _, err := f.Apply(bg, f.llmChange(3, NodeConfigure{ID: n, Patch: patch(`{"a":{"c":1}}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm below pinned: %v", err)
	}
	f.apply(user, 3, FieldReset{OwnerID: n, Path: "/a"})
	jsonEq(t, f.node(n).Config, `{"a":1}`)
	s = f.sources(n)
	if s["/a"].Source != SourceLLM || len(s) != 1 {
		t.Fatalf("after reset = %+v", s)
	}

	// LLM-sourced ancestor: the write turns /a into a pinned row that
	// remembers the LLM value.
	g := newFixture(t)
	if _, err := g.Apply(bg, g.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "x", Config: patch(`{"a":1}`)})); err != nil {
		t.Fatal(err)
	}
	g.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"a":{"b":3}}`)})
	s = g.sources(n)
	if s["/a"].Source != SourceUser || s["/a"].Replaced == nil || string(s["/a"].Replaced.Value) != "1" || s["/a"].Replaced.Source != SourceLLM {
		t.Fatalf("/a = %+v %+v", s["/a"], s["/a"].Replaced)
	}
	if _, err := g.Apply(bg, g.llmChange(2, NodeConfigure{ID: n, Patch: patch(`{"a":{"c":1}}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm below: %v", err)
	}
	g.apply(user, 2, FieldReset{OwnerID: n, Path: "/a"})
	jsonEq(t, g.node(n).Config, `{"a":1}`)
	s = g.sources(n)
	if s["/a"].Source != SourceLLM || len(s) != 1 {
		t.Fatalf("after reset = %+v", s)
	}
}
