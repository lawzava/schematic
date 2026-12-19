package model

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Provenance inside id-keyed arrays (design section 5): a person's choice
// pins the leaf they changed, found by item id, not the whole array.

const (
	pT1      = "/tables/~[t1]"
	pC1Name  = pT1 + "/columns/~[c1]/name"
	pC2      = pT1 + "/columns/~[c2]"
	pC3Name  = pT1 + "/columns/~[c3]/name"
	pC9Name  = pT1 + "/columns/~[c9]/name"
	tablesV1 = `{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c2","name":"amount","type":"integer"}]}]}`
)

// tablesWith is the tables patch with the given columns in table t1.
func tablesWith(cols ...string) json.RawMessage {
	return json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[` + strings.Join(cols, ",") + `]}]}`)
}

const (
	colFirst     = `{"id":"c1","name":"first","type":"text"}`
	colFirstName = `{"id":"c1","name":"first_name","type":"text"}`
	colAmount    = `{"id":"c2","name":"amount","type":"integer"}`
	colCreated   = `{"id":"c3","name":"created_at","type":"text"}`
	colAmount9   = `{"id":"c9","name":"amount","type":"integer"}`
)

func sourcesOf(f *fixture, owner string) map[string]Source {
	f.t.Helper()
	out := map[string]Source{}
	for p, s := range f.sources(owner) {
		out[p] = s.Source
	}
	return out
}

// TestM3PersonRenamesOneColumnTheLLMAddsAnother is the reported case: after
// a person renames one column, the LLM may still add an unrelated column;
// only renaming the person's column back is a proposal.
func TestM3PersonRenamesOneColumnTheLLMAddsAnother(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	if _, err := f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(tablesV1)})); err != nil {
		t.Fatal(err)
	}
	// The LLM's write is recorded per leaf, by id: no row for the whole array.
	want := map[string]Source{
		pT1 + "/id": SourceLLM, pT1 + "/name": SourceLLM,
		pT1 + "/columns/~[c1]/id": SourceLLM, pC1Name: SourceLLM, pT1 + "/columns/~[c1]/type": SourceLLM,
		pC2 + "/id": SourceLLM, pC2 + "/name": SourceLLM, pC2 + "/type": SourceLLM,
	}
	if got := sourcesOf(f, n); !maps.Equal(got, want) {
		t.Fatalf("sources after the LLM add = %v", got)
	}

	// A person renames column c1 in the inspector, which sends the whole array.
	f.apply(user, 1, NodeConfigure{ID: n, Patch: tablesWith(colFirstName, colAmount)})
	want[pC1Name] = SourceUser
	if got := sourcesOf(f, n); !maps.Equal(got, want) {
		t.Fatalf("sources after the rename = %v", got)
	}
	if s := f.sources(n)[pC1Name]; s.Replaced == nil || !s.Replaced.Present || string(s.Replaced.Value) != `"first"` || s.Replaced.Source != SourceLLM {
		t.Fatalf("renamed leaf replaced = %+v", s.Replaced)
	}

	// The LLM adds another column to the same table: applied directly.
	if _, err := f.Apply(bg, f.llmChange(2, NodeConfigure{ID: n, Patch: tablesWith(colFirstName, colAmount, colCreated)})); err != nil {
		t.Fatalf("LLM adding an unrelated column: %v", err)
	}
	jsonEq(t, f.node(n).Config, string(tablesWith(colFirstName, colAmount, colCreated)))
	src := sourcesOf(f, n)
	if src[pC1Name] != SourceUser || src[pC3Name] != SourceLLM || src[pT1+"/columns/~[c3]/type"] != SourceLLM {
		t.Fatalf("sources after the LLM add = %v", src)
	}

	// The LLM renames the person's column back: a proposal naming that leaf.
	head, hash := f.head(), f.hash()
	_, err := f.Apply(bg, f.llmChange(head, NodeConfigure{ID: n, Patch: tablesWith(colFirst, colAmount, colCreated)}))
	var pe *ProposalError
	if !errors.As(err, &pe) {
		t.Fatalf("renaming the pinned column back: %v, want a proposal", err)
	}
	if len(pe.Fields) != 1 || pe.Fields[0] != (FieldRef{OwnerID: n, Path: pC1Name, Source: SourceUser}) {
		t.Fatalf("proposal fields = %+v", pe.Fields)
	}
	if f.head() != head || f.hash() != hash {
		t.Fatal("a proposal changed the model")
	}

	// Accepting applies it as the person, with the same pin semantics as a
	// plain field: the leaf is the person's, reset still restores the LLM's.
	if _, err := f.Apply(bg, pe.Change.AsActor(user, "accept-1")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	jsonEq(t, f.node(n).Config, string(tablesWith(colFirst, colAmount, colCreated)))
	if s := f.sources(n)[pC1Name]; s.Source != SourceUser || s.Replaced == nil || string(s.Replaced.Value) != `"first"` || s.Replaced.Source != SourceLLM {
		t.Fatalf("accepted leaf = %+v %+v", s, s.Replaced)
	}
	if s := f.sources(n)[pC3Name]; s.Source != SourceLLM {
		t.Fatalf("an accepted proposal re-attributed an unchanged leaf: %+v", s)
	}
}

// TestM3ProposalIsDismissedWithoutTrace: a proposal is not applied until a
// person accepts it; dismissing it (dropping it, api package) leaves the
// model and its provenance as they were.
func TestM3ProposalIsDismissedWithoutTrace(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(tablesV1)}))
	f.apply(user, 1, NodeConfigure{ID: n, Patch: tablesWith(colFirstName, colAmount)})
	before := f.sources(n)
	ops := countRows(t, f, `SELECT COUNT(*) FROM op`)
	if _, err := f.Apply(bg, f.llmChange(2, NodeConfigure{ID: n, Patch: tablesWith(colFirst, colAmount)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("want a proposal, got %v", err)
	}
	if !maps.EqualFunc(before, f.sources(n), func(a, b FieldSource) bool { return a.Source == b.Source && a.OpID == b.OpID }) ||
		countRows(t, f, `SELECT COUNT(*) FROM op`) != ops {
		t.Fatal("a proposal left traces")
	}
	jsonEq(t, f.node(n).Config, string(tablesWith(colFirstName, colAmount)))
}

// TestM3PersonDeletesAColumnTheLLMAddsOneWithANewID: a person's deletion pins
// the absence of that item (its id); a new item with the same name is not
// that item.
func TestM3PersonDeletesAColumnTheLLMAddsOneWithANewID(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(tablesV1)}))
	f.apply(user, 1, NodeConfigure{ID: n, Patch: tablesWith(colFirst)})
	s := f.sources(n)[pC2]
	// As for a deleted object, the rows of its fields are kept for reset.
	if s.Source != SourceUser || s.Replaced == nil || !s.Replaced.Present || len(s.Replaced.Subtree) != 3 || s.Replaced.Subtree[1].Source != SourceLLM {
		t.Fatalf("deleted column row = %+v %+v", s, s.Replaced)
	}
	if _, ok := f.sources(n)[pC2+"/name"]; ok {
		t.Fatal("rows of a deleted column remain")
	}
	// The same id is the person's deleted column: a proposal.
	if _, err := f.Apply(bg, f.llmChange(2, NodeConfigure{ID: n, Patch: tablesWith(colFirst, colAmount)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("LLM re-adding the deleted id: %v, want a proposal", err)
	}
	// A new id with the same name: applied.
	if _, err := f.Apply(bg, f.llmChange(2, NodeConfigure{ID: n, Patch: tablesWith(colFirst, colAmount9)})); err != nil {
		t.Fatalf("LLM adding a new column with the same name: %v", err)
	}
	if got := sourcesOf(f, n)[pC9Name]; got != SourceLLM {
		t.Fatalf("new column source = %s", got)
	}
	// Reset of the deletion brings the column back (at the end: order is not
	// provenance).
	f.apply(user, 3, FieldReset{OwnerID: n, Path: pC2})
	jsonEq(t, f.node(n).Config, string(tablesWith(colFirst, colAmount9, colAmount)))
	if got := sourcesOf(f, n); got[pC2+"/name"] != SourceLLM || got[pC2] != "" {
		t.Fatalf("sources after reset of the deletion = %v", got)
	}
}

// TestM3ResetOfOnePinnedLeaf: reset restores one leaf and touches nothing else.
func TestM3ResetOfOnePinnedLeaf(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(tablesV1)}))
	f.apply(user, 1, NodeConfigure{ID: n, Patch: tablesWith(colFirstName, `{"id":"c2","name":"total","type":"integer"}`)})
	f.apply(user, 2, FieldReset{OwnerID: n, Path: pC1Name})
	jsonEq(t, f.node(n).Config, string(tablesWith(colFirst, `{"id":"c2","name":"total","type":"integer"}`)))
	src := f.sources(n)
	if s := src[pC1Name]; s.Source != SourceLLM || s.Replaced != nil || s.Rationale != "sane default for this task" {
		t.Fatalf("reset leaf = %+v", s)
	}
	if src[pC2+"/name"].Source != SourceUser {
		t.Fatalf("the other pinned leaf lost its pin: %+v", src[pC2+"/name"])
	}
	// The LLM may change the reset leaf again.
	if _, err := f.Apply(bg, f.llmChange(3, NodeConfigure{ID: n, Patch: tablesWith(`{"id":"c1","name":"given","type":"text"}`, `{"id":"c2","name":"total","type":"integer"}`)})); err != nil {
		t.Fatalf("LLM after reset: %v", err)
	}
}

// TestM3ReorderingStealsNoPins: the order of an id-keyed array is not
// provenance. Reordering records nothing and never becomes a proposal.
func TestM3ReorderingStealsNoPins(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(tablesV1)}))
	f.apply(user, 1, NodeConfigure{ID: n, Patch: tablesWith(colFirstName, colAmount)})
	before := f.sources(n)
	if _, err := f.Apply(bg, f.llmChange(2, NodeConfigure{ID: n, Patch: tablesWith(colAmount, colFirstName)})); err != nil {
		t.Fatalf("LLM reorder: %v", err)
	}
	f.apply(agentA, 3, NodeConfigure{ID: n, Patch: tablesWith(colFirstName, colAmount)})
	if !maps.EqualFunc(before, f.sources(n), func(a, b FieldSource) bool { return a.Source == b.Source && a.OpID == b.OpID }) {
		t.Fatalf("reordering changed provenance: %v", sourcesOf(f, n))
	}
}

// TestM3NonIDArraysStayWhole: an array whose items carry no id is still one
// leaf.
func TestM3NonIDArraysStayWhole(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.Apply(bg, f.llmChange(0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(`{"keys":["a","b"],"items":[{"name":"x"}]}`)}))
	f.apply(user, 1, NodeConfigure{ID: n, Patch: patch(`{"keys":["a","c"]}`)})
	if got := sourcesOf(f, n); !maps.Equal(got, map[string]Source{"/keys": SourceUser, "/items": SourceLLM}) {
		t.Fatalf("sources = %v", got)
	}
	if _, err := f.Apply(bg, f.llmChange(2, NodeConfigure{ID: n, Patch: patch(`{"keys":["a","b","c"]}`)})); !errors.Is(err, ErrPinned) {
		t.Fatalf("LLM over a whole pinned array: %v", err)
	}
}

// TestM3RowAtAnIDArrayPathIsExpandedOnWrite: a row at the path of an
// id-keyed array itself (an empty array written whole, or a store not yet
// migrated) holds no pin of its own: the first write into the array spreads
// it over the leaves of the items it covered.
func TestM3RowAtAnIDArrayPathIsExpandedOnWrite(t *testing.T) {
	f := newFixture(t)
	n := tid(1)
	f.apply(user, 0, NodeAdd{ID: n, Kind: "data", Slug: "store", Config: patch(`{"tables":[]}`)})
	if got := sourcesOf(f, n); !maps.Equal(got, map[string]Source{"/tables": SourceUser}) {
		t.Fatalf("sources = %v", got)
	}
	// The person's empty list does not stop the LLM adding a table.
	if _, err := f.Apply(bg, f.llmChange(1, NodeConfigure{ID: n, Patch: patch(tablesV1)})); err != nil {
		t.Fatalf("LLM adding a table to an empty list: %v", err)
	}
	got := sourcesOf(f, n)
	if _, ok := got["/tables"]; ok || got[pC1Name] != SourceLLM {
		t.Fatalf("sources = %v", got)
	}
}

// TestM3ProvenancePathsAreSortedAndDeterministic: the same write gives the
// same rows whatever the order of keys and items.
func TestM3ProvenancePathsAreSortedAndDeterministic(t *testing.T) {
	var runs [][]string
	for _, cfg := range []string{tablesV1, `{"tables":[{"columns":[{"type":"integer","name":"amount","id":"c2"},{"type":"text","id":"c1","name":"first"}],"name":"orders","id":"t1"}]}`} {
		f := newFixture(t)
		f.apply(user, 0, NodeAdd{ID: tid(1), Kind: "data", Slug: "store", Config: patch(cfg)})
		var paths []string
		for p := range f.sources(tid(1)) {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		runs = append(runs, paths)
	}
	if !slices.Equal(runs[0], runs[1]) {
		t.Fatalf("rows differ: %v / %v", runs[0], runs[1])
	}
}
