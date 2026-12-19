package edit_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// M6 (issue #115) on the LLM path: each tool call is its own change, so a
// step.call added before its edge is refused. The tool error names the edge
// to add; the model connects it and adds the step again, and both apply.
func TestM6LLMRepairsAStepAddedBeforeItsEdge(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "data", Slug: "shop", Config: []byte(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-id","name":"id","type":"text"}]}]}`)},
		model.NodeAdd{Kind: "logic", Slug: "report"})
	step := map[string]any{"kind": "step.call", "parent": "report", "slug": "load", "rationale": "The report reads orders.",
		"config": map[string]any{"target": "shop", "action": "list", "table": "orders"}}
	var toolError string
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		switch fake.Stage(req) {
		case 0:
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", step)}}, nil
		case 1:
			if res := fake.ToolResults(req); len(res) == 1 && res[0].IsError {
				toolError = res[0].Text
			}
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("b", "connect", map[string]any{"from": "report", "fromPort": "data-api", "to": "shop", "toPort": "data-api", "rationale": "The edge is the permission.", "config": map[string]any{"mode": "read"}}),
				fake.Call("c", "add_block", step),
			}}, nil
		}
		return &llm.Result{Text: "Added the step and its edge."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "load orders in the report", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolError, `Connect report's data-api port to shop's data-api port first`) {
		t.Fatalf("tool error = %q", toolError)
	}
	if len(out.Applied) != 2 {
		t.Fatalf("applied = %+v", out.Applied)
	}
	if r.node("load").ParentID != r.node("report").ID || len(r.snapshot().Edges) != 1 {
		t.Fatalf("model = %+v", r.snapshot())
	}
}

// M6 (step targets follow renames) on the LLM path: the model sets only
// target, and the platform stores the block's ID in targetId with the
// registry as its source, so it pins nothing. The catalog in the system
// prompt says so. After the model renames the block, its next edit of the
// step is checked against the block by ID and passes.
func TestM6LLMStepGetsItsTargetID(t *testing.T) {
	r := newRig(t)
	if !strings.Contains(edit.SystemPrompt(r.reg), "Managed by the platform: set target, not this.") {
		t.Fatal("the system prompt does not say that targetId is managed")
	}
	r.write(you, model.NodeAdd{Kind: "data", Slug: "shop", Config: []byte(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-id","name":"id","type":"text"}]},{"id":"t-notes","name":"notes","columns":[{"id":"c-nid","name":"id","type":"text"}]}]}`)},
		model.NodeAdd{Kind: "logic", Slug: "report"})
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		switch fake.Stage(req) {
		case 0:
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("a", "connect", map[string]any{"from": "report", "fromPort": "data-api", "to": "shop", "toPort": "data-api", "rationale": "The edge is the permission.", "config": map[string]any{"mode": "read"}}),
				fake.Call("b", "add_block", map[string]any{"kind": "step.call", "parent": "report", "slug": "load", "rationale": "The report reads orders.",
					"config": map[string]any{"target": "shop", "action": "list", "table": "orders"}}),
			}}, nil
		case 1:
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("c", "rename_block", map[string]any{"block": "shop", "slug": "orders-db", "rationale": "A clearer name."}),
				fake.Call("d", "configure_block", map[string]any{"block": "report/load", "patch": map[string]any{"table": "notes"}, "rationale": "The report reads notes."}),
			}}, nil
		}
		return &llm.Result{Text: "Done."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "load orders in the report", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Applied) != 4 {
		t.Fatalf("applied = %+v, failed = %+v", out.Applied, out)
	}
	load, shop := r.node("load"), r.node("orders-db")
	if want := `{"action":"list","table":"notes","target":"orders-db","targetId":"` + shop.ID + `"}`; string(load.Config) != want {
		t.Fatalf("step config = %s, want %s", load.Config, want)
	}
	if src := r.source(load.ID, "/targetId"); src.Source != model.SourceDefault {
		t.Fatalf("targetId source = %+v", src)
	}
}
