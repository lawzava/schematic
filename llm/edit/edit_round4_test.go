package edit_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// proposalFor makes a proposal by a configure_block of patch against a logic
// block whose retries are pinned (or, when pinPath is set, the config is
// replaced first). It returns the proposal.
func (r *rig) proposalFor(t *testing.T, setup string, patch string) edit.Proposal {
	t.Helper()
	id := r.write(you, model.NodeAdd{Kind: "integration", Slug: "report"}).IDs[0]
	r.write(you, model.NodeConfigure{ID: id, Patch: json.RawMessage(setup)})
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("c", "configure_block", map[string]any{
				"block": "report", "rationale": "Change it.", "patch": json.RawMessage(patch)})}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "change", Session: "tab-1"})
	if err != nil || len(out.Proposals) != 1 {
		t.Fatalf("run: %v, proposals %d, applied %d, errors %v", err, len(out.Proposals), len(out.Applied), out.Errors)
	}
	return out.Proposals[0]
}

// Codex round 3, finding 2: a merge patch creates {} where there was nothing,
// so the proposal is a real change and the new object is listed.
func TestEmptyObjectPatchCreatesSomething(t *testing.T) {
	r := newRig(t)
	p := r.proposalFor(t, `{"preset":"email"}`, `{"preset":"email","credentials":{}}`)
	fields, changes := edit.ProposalView(r.snapshot(), p)
	if !changes {
		t.Fatal("a patch that creates an object was dropped as a no-op")
	}
	if len(fields) != 1 || fields[0].Path != "/credentials" || string(fields[0].Proposed) != "{}" {
		t.Errorf("fields = %+v, want /credentials {}", fields)
	}
}

// An exact no-op is still dropped: every leaf equals the stored value and the
// object it creates already exists.
func TestExactNoOpIsStillDropped(t *testing.T) {
	r := newRig(t)
	p := r.proposalFor(t, `{"preset":"email","credentials":{"apiKey":"MAIL_KEY"}}`, `{"preset":"email","credentials":{"apiKey":"MAIL_KEY"}}`)
	if fields, changes := edit.ProposalView(r.snapshot(), p); changes || len(fields) != 0 {
		t.Errorf("a no-op proposal is offered: changes=%v fields=%+v", changes, fields)
	}
	p = r.proposalForExisting(t, `{"preset":"email","credentials":{}}`)
	if fields, changes := edit.ProposalView(r.snapshot(), p); changes || len(fields) != 0 {
		t.Errorf("an empty-object patch over an existing object is offered: %+v", fields)
	}
}

func (r *rig) proposalForExisting(t *testing.T, patch string) edit.Proposal {
	t.Helper()
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("c", "configure_block", map[string]any{
				"block": "report", "rationale": "Change it.", "patch": json.RawMessage(patch)})}}, nil
		}
		return &llm.Result{Text: "ok"}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "change", Session: "tab-1"})
	if err != nil || len(out.Proposals) != 1 {
		t.Fatalf("run: %v, proposals %d", err, len(out.Proposals))
	}
	return out.Proposals[0]
}

// Codex round 3, finding 1: an array that changes under a pinned descendant is
// a change. The whole array is listed. The snapshot and proposal are built by
// hand: an operation cannot pin a path below an array, but the provenance rows
// of a snapshot can name one.
func TestArrayChangeUnderAPinnedDescendantIsShown(t *testing.T) {
	snap := &model.Snapshot{Nodes: []model.Node{{ID: "n1", Slug: "x", Kind: "logic",
		Config: json.RawMessage(`{"items":[{"name":"A"},{"name":"B"}]}`)}}}
	p := edit.Proposal{
		Change: model.Change{Ops: []model.Op{model.NodeConfigure{ID: "n1", Patch: json.RawMessage(`{"items":[{"name":"A"},{"name":"C"}]}`)}}},
		Fields: []model.FieldRef{{OwnerID: "n1", Path: "/items/0/name", Source: model.SourceUser}},
	}
	fields, changes := edit.ProposalView(snap, p)
	if !changes {
		t.Fatal("an array change under a pinned descendant was dropped")
	}
	found := false
	for _, f := range fields {
		if f.Path == "/items" && strings.Contains(string(f.Current), "B") && strings.Contains(string(f.Proposed), "C") {
			found = true
		}
	}
	if !found {
		t.Errorf("fields = %+v, want /items from B to C", fields)
	}
	// The same array again is a no-op.
	p.Change.Ops = []model.Op{model.NodeConfigure{ID: "n1", Patch: json.RawMessage(`{"items":[{"name":"A"},{"name":"B"}]}`)}}
	if fields, changes := edit.ProposalView(snap, p); changes || len(fields) != 0 {
		t.Errorf("an identical array is offered: %+v", fields)
	}
}

// Codex round 3, finding 3: a log failure on a call that was then retried is
// not lost; it is on the outcome.
func TestFirstCallLogFailureIsNotSilentAfterARetry(t *testing.T) {
	r := newRig(t)
	n := 0
	prov := fake.New(func(llm.Request) (*llm.Result, error) {
		n++
		if n == 1 {
			return nil, llm.NewAPIError(401, "invalid_token", "", "", "expired", "r")
		}
		return &llm.Result{Text: "ok"}, nil
	})
	run := r.runner(prov)
	run.Host = &flakyLogHost{storeHost: storeHost{r.store}, failFirst: true}
	run.Refresh = func(context.Context, error) (bool, error) { return true, nil }
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "cannot log") {
		t.Errorf("warnings = %v, want the failed log of the first call", out.Warnings)
	}
}

type flakyLogHost struct {
	storeHost
	failFirst bool
	failed    bool
}

func (h *flakyLogHost) LogCall(ctx context.Context, c model.LLMCall) error {
	if h.failFirst && !h.failed {
		h.failed = true
		return context.Canceled
	}
	return h.storeHost.LogCall(ctx, c)
}

// Whatever shape a patch has, a proposal that changes something never shows
// an empty field list: an object created only by null deletes, or written
// with whitespace, still appears.
func TestCreatedObjectIsAlwaysListed(t *testing.T) {
	for name, patch := range map[string]string{
		"null-only object": `{"preset":"email","credentials":{"absent":null}}`,
		"spaced empty":     `{"preset":"email","credentials":{ }}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.proposalFor(t, `{"preset":"email"}`, patch)
			fields, changes := edit.ProposalView(r.snapshot(), p)
			if !changes {
				t.Fatal("dropped as a no-op")
			}
			if len(fields) == 0 {
				t.Fatal("a change with no listed field")
			}
		})
	}
}
