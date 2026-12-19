package edit_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// Issue #116 (a): the model can put many operations into one apply_changes
// call. Each item is applied as its own change, in order, and a later item can
// name a block an earlier item added.
func TestBatchToolAppliesEveryItemAsItsOwnChange(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("b1", "apply_changes", map[string]any{"changes": []any{
				map[string]any{"tool": "add_block", "args": map[string]any{"kind": "data", "slug": "store", "rationale": "Storage."}},
				map[string]any{"tool": "add_block", "args": map[string]any{"kind": "logic", "slug": "report", "rationale": "The job."}},
				map[string]any{"tool": "add_block", "args": map[string]any{"kind": "trigger.schedule", "slug": "nightly", "parent": "report",
					"config": json.RawMessage(`{"cron":"0 2 * * *"}`), "rationale": "At 02:00."}},
				map[string]any{"tool": "connect", "args": map[string]any{"from": "report", "fromPort": "data-api", "to": "store", "toPort": "data-api", "rationale": "Reads orders."}},
			}})}}, nil
		}
		return &llm.Result{Text: "Done."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "nightly report", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Applied) != 4 || len(out.Errors) != 0 || out.Turns != 2 || out.Stop != edit.StopDone {
		t.Fatalf("outcome = %+v", out)
	}
	ids := map[string]bool{}
	for _, a := range out.Applied {
		ids[a.ChangeID] = true
		if a.Rationale == "" || a.Tool == "apply_changes" {
			t.Errorf("applied = %+v", a)
		}
	}
	if len(ids) != 4 {
		t.Errorf("change IDs = %v, want 4 separate changes", ids)
	}
	if len(r.snapshot().Edges) != 1 {
		t.Errorf("edges = %+v", r.snapshot().Edges)
	}
	fb := fake.ToolResults(prov.Requests()[1])
	if len(fb) != 1 || fb[0].ToolCallID != "b1" || fb[0].IsError || strings.Count(fb[0].Text, `"ok":true`) != 4 {
		t.Errorf("batch result = %+v", fb)
	}
}

// A failed item does not stop the others; the model gets the error of that
// item by its index.
func TestBatchItemFailureIsReportedByIndex(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("b1", "apply_changes", map[string]any{"changes": []any{
				map[string]any{"tool": "add_block", "args": map[string]any{"kind": "data", "slug": "store", "rationale": "Storage."}},
				map[string]any{"tool": "add_block", "args": map[string]any{"kind": "nope", "slug": "x", "rationale": "Bad."}},
				map[string]any{"tool": "add_block", "args": map[string]any{"kind": "users", "slug": "users", "rationale": "Sign-in."}},
			}})}}, nil
		}
		return &llm.Result{Text: "Done."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Applied) != 2 || len(r.snapshot().Nodes) != 2 {
		t.Fatalf("applied = %+v", out.Applied)
	}
	fb := fake.ToolResults(prov.Requests()[1])
	if len(fb) != 1 || !fb[0].IsError {
		t.Fatalf("batch result = %+v", fb)
	}
	var res struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal([]byte(fb[0].Text), &res); err != nil || len(res.Results) != 3 {
		t.Fatalf("batch result = %s (%v)", fb[0].Text, err)
	}
	if res.Results[1]["error"] == nil || res.Results[0]["ok"] != true || res.Results[2]["ok"] != true {
		t.Errorf("results = %+v", res.Results)
	}
}

// The system prompt tells the model to batch and how many turns it has.
func TestSystemPromptAsksForBatching(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "ok"}, nil })
	if _, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"}); err != nil {
		t.Fatal(err)
	}
	req := prov.Requests()[0]
	if !strings.Contains(req.System, "apply_changes") {
		t.Error("the system prompt does not mention apply_changes")
	}
	if want := "at most 24 turns and 180 seconds"; !strings.Contains(req.Messages[0].Text, want) {
		t.Errorf("the user message does not state the limits (%q):\n%s", want, req.Messages[0].Text)
	}
	found := false
	for _, tl := range req.Tools {
		found = found || tl.Name == "apply_changes"
	}
	if !found {
		t.Error("the apply_changes tool is not offered")
	}
}

// The turn limit is high enough for a model that makes one call per turn on
// the tester-guide step 7 prompt (11 changes in the successful real run).
func TestTurnLimitFitsAOneCallPerTurnModel(t *testing.T) {
	if edit.DefaultMaxTurns < 20 {
		t.Errorf("DefaultMaxTurns = %d, want at least 20", edit.DefaultMaxTurns)
	}
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		n := fake.Stage(req)
		if n == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "logic", "slug": "job", "rationale": "The job."})}}, nil
		}
		return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("n", "add_note", map[string]any{"block": "job", "body": "step", "rationale": "Keep going."})}}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stop != edit.StopMaxTurns || out.Turns != edit.DefaultMaxTurns || len(out.Applied) != edit.DefaultMaxTurns {
		t.Errorf("stop %s turns %d applied %d", out.Stop, out.Turns, len(out.Applied))
	}
}

// The wall-clock budget, not the turn count, is the real bound: a run that is
// over its time budget starts no new turn.
func TestTimeBudgetStopsTheRun(t *testing.T) {
	r := newRig(t)
	clock := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		clock = clock.Add(time.Minute) // every turn takes a minute
		return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "users", "slug": "u" + string(rune('a'+fake.Stage(req))), "rationale": "More."})}}, nil
	})
	run := r.runner(prov)
	run.Now = func() time.Time { return clock }
	run.MaxDuration = 3 * time.Minute
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stop != edit.StopTimeLimit || out.Turns != 3 || len(out.Applied) != 3 {
		t.Errorf("stop %s turns %d applied %d", out.Stop, out.Turns, len(out.Applied))
	}
	if edit.DefaultMaxDuration <= 0 || edit.DefaultMaxDuration >= 5*time.Minute {
		t.Errorf("DefaultMaxDuration = %v, want below the server's 5 minute prompt timeout", edit.DefaultMaxDuration)
	}
}

// Issue #116 (e): a run that ends normally still lists the calls that failed
// and were never repaired, with their reasons.
func TestUnrepairedFailuresAreListedWhenTheRunEndsNormally(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "data", Slug: "store"})
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("a", "add_block", map[string]any{"kind": "data", "slug": "store", "displayName": "Store", "rationale": "Storage."}),
				fake.Call("b", "add_block", map[string]any{"kind": "logic", "slug": "report", "rationale": "The job."}),
				fake.Call("c", "connect", map[string]any{"from": "report", "fromPort": "nope", "to": "store", "toPort": "data-api", "rationale": "Reads."}),
				fake.Call("d", "add_block", map[string]any{"kind": "users", "slug": "users", "rationale": "Sign-in."}),
			}}, nil
		}
		return &llm.Result{Text: "All set."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stop != edit.StopDone || len(out.Applied) != 2 {
		t.Fatalf("outcome = %+v", out)
	}
	if len(out.Errors) != 2 || !strings.HasPrefix(out.Errors[0], `add block "store": duplicate`) || !strings.HasPrefix(out.Errors[1], `connect "report" to "store": invalid`) ||
		!strings.Contains(out.Errors[1], "nope") {
		t.Errorf("errors = %q", out.Errors)
	}
}

// A failure the model fixes in a later turn, with a call for the same
// intent, is not listed. A slug clash fixed with another slug and the same
// display name counts; the other failure stays.
func TestRepairedFailuresAreNotListed(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "data", Slug: "store"})
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		switch fake.Stage(req) {
		case 0:
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("a", "add_block", map[string]any{"kind": "data", "slug": "store", "rationale": "Storage."}),
				fake.Call("b", "add_block", map[string]any{"kind": "data", "slug": "x", "config": json.RawMessage(`{"tables":"oops"}`), "rationale": "Bad."}),
			}}, nil
		case 1:
			return &llm.Result{ToolCalls: []llm.ToolCall{
				fake.Call("c", "add_block", map[string]any{"kind": "data", "slug": "store-2", "displayName": "Store", "rationale": "Storage, new slug."}),
			}}, nil
		}
		return &llm.Result{Text: "All set."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	// The slug clash was repaired; the bad config of "x" was not.
	if len(out.Applied) != 1 || len(out.Errors) != 1 || !strings.HasPrefix(out.Errors[0], `add block "x"`) {
		t.Errorf("applied %d errors %q", len(out.Applied), out.Errors)
	}
}

// A call that fails the same way turn after turn is listed once.
func TestRepeatedFailureIsListedOnce(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) < 2 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{
				"kind": "data", "slug": "data", "rationale": "Storage.", "config": json.RawMessage(`{"tables":"oops"}`)})}}, nil
		}
		return &llm.Result{Text: "Gave up."}, nil
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stop != edit.StopDone || len(out.Errors) != 1 {
		t.Errorf("stop %s errors %q", out.Stop, out.Errors)
	}
}

// Issue #116 (a): "continue" after a run that stopped early sees the earlier
// request and what it applied, next to the current model.
func TestPreviousUnfinishedRequestReachesTheNextPrompt(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "ok"}, nil })
	prev := &edit.Previous{Prompt: "every night at 02:00 UTC, build a report", Stop: edit.StopMaxTurns, Applied: []string{`Add logic block "nightly-report"`}}
	if _, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "continue", Session: "tab-1", Previous: prev}); err != nil {
		t.Fatal(err)
	}
	msg := prov.Requests()[0].Messages[0].Text
	for _, want := range []string{"every night at 02:00 UTC, build a report", "turn limit", `Add logic block "nightly-report"`, "Request: continue"} {
		if !strings.Contains(msg, want) {
			t.Errorf("user message lacks %q:\n%s", want, msg)
		}
	}
}

// Unfinished reports which stops leave the request half done.
func TestUnfinishedStops(t *testing.T) {
	for stop, want := range map[edit.Stop]bool{edit.StopDone: false, edit.StopRefusal: false, edit.StopMaxTurns: true,
		edit.StopTimeLimit: true, edit.StopRepairLimit: true, edit.StopMaxTokens: true} {
		if got := stop.Unfinished(); got != want {
			t.Errorf("%s.Unfinished() = %v", stop, got)
		}
	}
}
