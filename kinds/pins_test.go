package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

// TestM3ResetOfARequiredFieldOfANewItemFailsCleanly: a field of an item a
// person added replaced nothing, so its reset removes it. For a required
// field the registry refuses that with a readable message, and nothing
// changes: config, provenance and revision stay.
func TestM3ResetOfARequiredFieldOfANewItemFailsCleanly(t *testing.T) {
	f := graph(t)
	f.ok(model.NodeAdd{ID: gid(1), Kind: "data", Slug: "store", Config: json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-total","name":"total","type":"integer"}]}]}`)})
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-total","name":"total","type":"integer"},{"id":"c-note","name":"note","type":"text"}]}]}`)})
	ctx := context.Background()
	before, _ := f.s.Snapshot(ctx, f.project)
	rowsBefore, _ := f.s.FieldSources(ctx, gid(1))
	err := f.apply(model.ActorUser, model.FieldReset{OwnerID: gid(1), Path: "/tables/~[t-orders]/columns/~[c-note]/name"})
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "name") {
		t.Fatalf("reset of a required field = %v, want a readable invalid error", err)
	}
	t.Logf("message: %v", err)
	after, _ := f.s.Snapshot(ctx, f.project)
	rowsAfter, _ := f.s.FieldSources(ctx, gid(1))
	if after.Revision != before.Revision || string(after.Nodes[0].Config) != string(before.Nodes[0].Config) || len(rowsAfter) != len(rowsBefore) {
		t.Fatalf("a refused reset changed state: rev %d->%d", before.Revision, after.Revision)
	}
	// An optional field of the same item resets to its default.
	f.ok(model.FieldReset{OwnerID: gid(1), Path: "/tables/~[t-orders]/columns/~[c-note]/unique"})
}

// TestM3RenamedColumnStaysPinnedWithRegistryDefaults is the reported case on
// the real data kind: the registry fills column defaults, and the LLM sends
// columns without them, as a real model does. After a person renames one
// column, the LLM adds created_at directly; renaming the column back is a
// proposal naming only that leaf.
func TestM3RenamedColumnStaysPinnedWithRegistryDefaults(t *testing.T) {
	f := graph(t)
	tables := func(first string, extra ...string) json.RawMessage {
		cols := append([]string{`{"id":"c-first","name":"` + first + `","type":"text"}`, `{"id":"c-total","name":"total","type":"integer"}`}, extra...)
		return json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[` + strings.Join(cols, ",") + `]}]}`)
	}
	if err := f.apply(model.ActorLLM, model.NodeAdd{ID: gid(1), Kind: "data", Slug: "store", Config: tables("first")}); err != nil {
		t.Fatal(err)
	}
	f.ok(model.NodeConfigure{ID: gid(1), Patch: tables("first_name")})
	created := `{"id":"c-created","name":"created_at","type":"text"}`
	if err := f.apply(model.ActorLLM, model.NodeConfigure{ID: gid(1), Patch: tables("first_name", created)}); err != nil {
		t.Fatalf("LLM adding created_at after a hand rename: %v", err)
	}
	rows, err := f.s.FieldSources(context.Background(), gid(1))
	if err != nil {
		t.Fatal(err)
	}
	src := map[string]model.Source{}
	for _, r := range rows {
		src[r.Path] = r.Source
	}
	const base = "/tables/~[t-orders]/columns/"
	if src[base+"~[c-first]/name"] != model.SourceUser || src[base+"~[c-created]/name"] != model.SourceLLM ||
		src[base+"~[c-created]/nullable"] != model.SourceLLM || src[base+"~[c-first]/nullable"] != model.SourceLLM {
		t.Fatalf("sources = %v", src)
	}
	for p, s := range src {
		if s == model.SourceUser && p != base+"~[c-first]/name" {
			t.Fatalf("the rename pinned more than its leaf: %s", p)
		}
	}
	err = f.apply(model.ActorLLM, model.NodeConfigure{ID: gid(1), Patch: tables("first", created)})
	var pe *model.ProposalError
	if !errors.As(err, &pe) || len(pe.Fields) != 1 || pe.Fields[0].Path != base+"~[c-first]/name" {
		t.Fatalf("renaming the column back: %v", err)
	}
}
