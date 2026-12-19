package edit_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/model"
)

// TestM3ProposalNamesThePinnedColumnByID: a proposal against a pinned leaf
// inside an id-keyed array shows that leaf (current and proposed value),
// and the rest of the array change item by item, not the whole array again.
func TestM3ProposalNamesThePinnedColumnByID(t *testing.T) {
	const pinned = "/tables/~[t1]/columns/~[c1]/name"
	snap := &model.Snapshot{Nodes: []model.Node{{ID: "n1", Slug: "store", Kind: "data",
		Config: json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name"},{"id":"c2","name":"total"}]}]}`)}}}
	p := edit.Proposal{
		Change: model.Change{Ops: []model.Op{model.NodeConfigure{ID: "n1",
			Patch: json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first"},{"id":"c2","name":"total"},{"id":"c3","name":"created_at"}]}]}`)}}},
		Fields: []model.FieldRef{{OwnerID: "n1", Path: pinned, Source: model.SourceUser}},
	}
	fields, changes := edit.ProposalView(snap, p)
	if !changes {
		t.Fatal("no change")
	}
	type row struct{ path, cur, prop string }
	var got []row
	for _, f := range fields {
		got = append(got, row{f.Path, string(f.Current), string(f.Proposed)})
	}
	want := []row{
		{pinned, `"first_name"`, `"first"`},
		{"/tables/~[t1]/columns/~[c3]", "", `{"id":"c3","name":"created_at"}`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields = %+v\nwant %+v", got, want)
	}
	if fs := edit.ProposalFields(snap, p); len(fs) != 1 || string(fs[0].Current) != `"first_name"` || string(fs[0].Proposed) != `"first"` {
		t.Fatalf("ProposalFields = %+v", fs)
	}
}

// TestM3ProposalViewIsJudgedOnTheNormalizedConfig: the LLM sends columns
// without the defaults the registry fills in (nullable, primary, unique), as
// a real model does. The store normalizes before it compares, so the review
// must too: only the renamed name is listed, no default shows as removed.
func TestM3ProposalViewIsJudgedOnTheNormalizedConfig(t *testing.T) {
	v := kinds.NewValidator(kinds.New())
	n := model.Node{ID: "n1", Slug: "store", Kind: "data", KindVersion: 1,
		Config: json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name","type":"text"},{"id":"c2","name":"total","type":"integer"}]}]}`)}
	cfg, err := v.ValidateNode(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	n.Config = cfg
	snap := &model.Snapshot{Nodes: []model.Node{n}}
	p := edit.Proposal{
		Change: model.Change{Ops: []model.Op{model.NodeConfigure{ID: "n1",
			Patch: json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first","type":"text"},{"id":"c2","name":"total","type":"integer"}]}]}`)}}},
		Fields: []model.FieldRef{{OwnerID: "n1", Path: "/tables/~[t1]/columns/~[c1]/name", Source: model.SourceUser}},
	}
	fields, changes := edit.ProposalViewNormalized(snap, p, v)
	if !changes || len(fields) != 1 || fields[0].Path != "/tables/~[t1]/columns/~[c1]/name" || string(fields[0].Proposed) != `"first"` {
		t.Fatalf("fields = %+v", fields)
	}
	// Leaving out defaults alone is no change at all.
	p.Change.Ops = []model.Op{model.NodeConfigure{ID: "n1",
		Patch: json.RawMessage(`{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"first_name","type":"text"},{"id":"c2","name":"total","type":"integer"}]}]}`)}}
	if fields, changes := edit.ProposalViewNormalized(snap, p, v); changes || len(fields) != 0 {
		t.Fatalf("a defaults-only proposal = %+v, %v", fields, changes)
	}
}
