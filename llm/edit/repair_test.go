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

// repairRun runs a prompt whose first tool call is first; the model reads
// the tool error and sends second. It returns the tool error and the outcome.
func repairRun(t *testing.T, r *rig, prompt string, first, second llm.ToolCall) (string, *edit.Outcome) {
	t.Helper()
	var toolError string
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		switch fake.Stage(req) {
		case 0:
			return &llm.Result{ToolCalls: []llm.ToolCall{first}}, nil
		case 1:
			if res := fake.ToolResults(req); len(res) == 1 && res[0].IsError {
				toolError = res[0].Text
				var body struct{ Error string }
				if json.Unmarshal([]byte(toolError), &body) == nil && body.Error != "" {
					toolError = body.Error
				}
			}
			return &llm.Result{ToolCalls: []llm.ToolCall{second}}, nil
		}
		return &llm.Result{Text: "Done."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: prompt, Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	return toolError, out
}

// Issue #126 item 1 on the LLM path: a new data block that reuses a table
// name of another block is refused; the tool error says the names are shared
// and to choose another, and the model adds the block with another name.
func TestLLMRepairsATableNameClash(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "data", Slug: "walk-shop", Config: []byte(`{"tables":[{"id":"t-customers","name":"customers","columns":[{"id":"c-id","name":"id","type":"text"}]}]}`)})
	block := func(table string) map[string]any {
		return map[string]any{"kind": "data", "slug": "sales", "rationale": "Store customers and orders.",
			"config": map[string]any{"tables": []any{map[string]any{"id": "t-1", "name": table, "columns": []any{map[string]any{"id": "c-1", "name": "id", "type": "text"}}}}}}
	}
	toolError, out := repairRun(t, r, "store customers and orders in a new data block",
		fake.Call("a", "add_block", block("customers")), fake.Call("b", "add_block", block("sales_customers")))
	if !strings.Contains(toolError, `Table name "customers" is already used by data block "walk-shop". Table names are shared by all data blocks of a project: choose another name.`) {
		t.Fatalf("tool error = %q", toolError)
	}
	if len(out.Applied) != 1 || r.node("sales").Kind != "data" {
		t.Fatalf("applied = %+v", out.Applied)
	}
}

// Issue #126 item 3 on the LLM path: a step that sends through an http-api
// integration is refused; the tool error names the action the preset
// supports, and the model adds the step with it.
func TestLLMRepairsAStepActionTheIntegrationLacks(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"}, model.NodeAdd{Kind: "integration", Slug: "integration", Config: []byte(`{"preset":"http-api","baseURL":"https://api.example.test"}`)})
	r.write(you, model.EdgeConnect{From: r.node("report").ID, FromPort: "outbound", To: r.node("integration").ID, ToPort: "outbound"})
	step := func(action string) map[string]any {
		return map[string]any{"kind": "step.call", "parent": "report", "slug": "send-report", "rationale": "Send the report.",
			"config": map[string]any{"target": "integration", "action": action, "input": map[string]any{"path": "/reports"}}}
	}
	toolError, out := repairRun(t, r, "send the report through the integration",
		fake.Call("a", "add_block", step("send")), fake.Call("b", "add_block", step("request")))
	if !strings.Contains(toolError, `/action: Step "send-report" uses action "send", but integration "integration" is an http-api integration, which supports request. Use request, or set the integration's preset to email.`) {
		t.Fatalf("tool error = %q", toolError)
	}
	if len(out.Applied) != 1 || r.node("send-report").ParentID != r.node("report").ID {
		t.Fatalf("applied = %+v", out.Applied)
	}
}
