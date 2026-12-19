package model

import (
	"errors"
	"testing"
)

// Resetting a field below a pinned /a must not drop the pin on /a.
func TestM3DescendantResetKeepsAncestorPin(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	if _, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "x", Config: patch(`{"a":1}`)})); err != nil {
		t.Fatal(err)
	}
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"a":2}`)})
	f.apply(agentA, 2, NodeConfigure{ID: n, Patch: patch(`{"a":{"b":3}}`)})
	f.apply(user, 3, FieldReset{OwnerID: n, Path: "/a/b"})
	jsonEq(t, f.node(n).Config, `{"a":{}}`)
	s := f.sources(n)
	if s["/a"].Source != SourceUser {
		t.Fatalf("/a row lost: %+v", s)
	}
	if _, ok := s["/a/b"]; ok {
		t.Fatal("/a/b row remains")
	}
	head := f.head()
	if _, err := f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: patch(`{"a":4}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("llm over pinned /a: %v", err)
	}
	// Reset of /a itself still restores the LLM value.
	f.apply(user, head, FieldReset{OwnerID: n, Path: "/a"})
	jsonEq(t, f.node(n).Config, `{"a":1}`)
}
