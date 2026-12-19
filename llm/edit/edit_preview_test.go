package edit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/model"
)

// proposalOf applies ops as the LLM and returns the proposal the store makes
// of them, with the snapshot it was made against.
func (r *rig) proposalOf(ops ...model.Op) (edit.Proposal, *model.Snapshot) {
	r.t.Helper()
	snap := r.snapshot()
	_, err := r.store.Apply(context.Background(), model.Change{ProjectID: r.project, BaseRevision: snap.Revision, IdempotencyKey: "llm-preview",
		Actor: model.Actor{Type: model.ActorLLM, ID: "fake-model", Session: "tab-1"}, Ops: ops})
	var pe *model.ProposalError
	if !errors.As(err, &pe) {
		r.t.Fatalf("want a proposal, got %v", err)
	}
	return edit.Proposal{Change: pe.Change, Fields: pe.Fields}, snap
}

// field returns the listed field at path.
func field(fields []edit.FieldView, path string) (edit.FieldView, bool) {
	for _, f := range fields {
		if f.Path == path {
			return f, true
		}
	}
	return edit.FieldView{}, false
}

// F4: the preview normalizes against the graph as it is before the
// operation, as the store does. Renaming a referenced table makes the store
// follow a person's column ref; the preview lists that ref change.
func TestM3ProposalPreviewShowsAFollowedColumnRef(t *testing.T) {
	r := newRig(t)
	const tables = `{"tables":[{"id":"t-customers","name":"%s","columns":[{"id":"c-id","name":"id","type":"text","primary":true}]},` +
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-oid","name":"id","type":"text","primary":true},{"id":"c-cust","name":"customer_id","type":"text","ref":"customers.id"}]}]}`
	id := r.write(you, model.NodeAdd{Kind: "data", Slug: "store", Config: json.RawMessage(fmt.Sprintf(tables, "customers"))}).IDs[0]
	p, snap := r.proposalOf(model.NodeConfigure{ID: id, Patch: json.RawMessage(fmt.Sprintf(tables, "clients"))})
	const ref = "/tables/~[t-orders]/columns/~[c-cust]/ref"
	fields, changes := edit.ProposalViewNormalized(snap, p, kinds.NewValidator(r.reg))
	f, ok := field(fields, ref)
	if !changes || !ok || string(f.Current) != `"customers.id"` || string(f.Proposed) != `"clients.id"` {
		t.Fatalf("followed ref not previewed: %+v", fields)
	}
	if f, ok := field(fields, "/tables/~[t-customers]/name"); !ok || string(f.Proposed) != `"clients"` {
		t.Fatalf("renamed table not previewed: %+v", fields)
	}
	// What the preview shows is what accepting writes.
	if _, err := r.store.Apply(context.Background(), p.Change.AsActor(you, "accept")); err != nil {
		t.Fatal(err)
	}
	var after struct {
		Tables []struct {
			Columns []struct{ Ref *string }
		}
	}
	for _, n := range r.snapshot().Nodes {
		if n.ID == id {
			_ = json.Unmarshal(n.Config, &after)
		}
	}
	if got := after.Tables[1].Columns[1].Ref; got == nil || *got != "clients.id" {
		t.Fatalf("accepted ref = %v", got)
	}
}

// F4: a step.call whose target a person chose is pointed at another block by
// the LLM. The store rewrites targetId with it (an implied write); the
// preview lists targetId with the new block's ID.
func TestM3ProposalPreviewShowsAStepCallNameAndIDPair(t *testing.T) {
	r := newRig(t)
	d1 := r.write(you, model.NodeAdd{Kind: "data", Slug: "d1", Config: json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-o","name":"id","type":"text"}]}]}`)}).IDs[0]
	d2 := r.write(you, model.NodeAdd{Kind: "data", Slug: "d2", Config: json.RawMessage(`{"tables":[{"id":"t-archive","name":"archive","columns":[{"id":"c-a","name":"id","type":"text"}]}]}`)}).IDs[0]
	logic := r.write(you, model.NodeAdd{Kind: "logic", Slug: "job"}).IDs[0]
	r.write(you,
		model.EdgeConnect{From: logic, FromPort: "data-api", To: d1, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)},
		model.EdgeConnect{From: logic, FromPort: "data-api", To: d2, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	step := r.write(you, model.NodeAdd{Kind: "step.call", Parent: logic, Slug: "load", Config: json.RawMessage(`{"target":"d1","action":"list","table":"orders"}`)}).IDs[0]
	p, snap := r.proposalOf(model.NodeConfigure{ID: step, Patch: json.RawMessage(`{"target":"d2","table":"archive"}`)})
	fields, _ := edit.ProposalViewNormalized(snap, p, kinds.NewValidator(r.reg))
	f, ok := field(fields, "/targetId")
	if !ok || string(f.Current) != `"`+d1+`"` || string(f.Proposed) != `"`+d2+`"` {
		t.Fatalf("targetId not previewed as %s -> %s: %+v", d1, d2, fields)
	}
	if f, ok := field(fields, "/target"); !ok || string(f.Proposed) != `"d2"` {
		t.Fatalf("target not previewed: %+v", fields)
	}
}

// Review F6: a step.call proposal that changes its action by trigger slug
// previews the new trigger's ID, as accepting it stores.
func TestM3ProposalPreviewShowsATriggerChosenBySlug(t *testing.T) {
	r := newRig(t)
	caller := r.write(you, model.NodeAdd{Kind: "logic", Slug: "caller"}).IDs[0]
	callee := r.write(you, model.NodeAdd{Kind: "logic", Slug: "callee"}).IDs[0]
	run := r.write(you, model.NodeAdd{Kind: "trigger.event", Parent: callee, Slug: "run"}).IDs[0]
	stop := r.write(you, model.NodeAdd{Kind: "trigger.event", Parent: callee, Slug: "stop"}).IDs[0]
	r.write(you, model.EdgeConnect{From: caller, FromPort: "call", To: callee, ToPort: "invoke"})
	step := r.write(you, model.NodeAdd{Kind: "step.call", Parent: caller, Slug: "go", Config: json.RawMessage(`{"target":"callee","action":"run"}`)}).IDs[0]
	p, snap := r.proposalOf(model.NodeConfigure{ID: step, Patch: json.RawMessage(`{"action":"stop"}`)})
	fields, _ := edit.ProposalViewNormalized(snap, p, kinds.NewValidator(r.reg))
	f, ok := field(fields, "/actionId")
	if !ok || string(f.Current) != `"`+run+`"` || string(f.Proposed) != `"`+stop+`"` {
		t.Fatalf("actionId not previewed as %s -> %s: %+v", run, stop, fields)
	}
}
