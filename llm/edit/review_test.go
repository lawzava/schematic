package edit_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// scripted turns: each entry answers one stage; past the end the model says
// "done".
func turns(calls ...[]llm.ToolCall) *fake.Provider {
	return fake.New(func(req llm.Request) (*llm.Result, error) {
		if s := fake.Stage(req); s < len(calls) {
			return &llm.Result{ToolCalls: calls[s]}, nil
		}
		return &llm.Result{Text: "Done."}, nil
	})
}

func configure(id, block, patch string) llm.ToolCall {
	return fake.Call(id, "configure_block", map[string]any{"block": block, "patch": json.RawMessage(patch), "rationale": "Tune it."})
}

func (r *rig) runErrors(p llm.Provider) []string {
	r.t.Helper()
	out, err := r.runner(p).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		r.t.Fatal(err)
	}
	return out.Errors
}

// F1: a later success on another field of the same block does not repair a
// failure; the same field does.
func TestRepairNeedsTheSameFields(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"})
	errs := r.runErrors(turns(
		[]llm.ToolCall{configure("a", "report", `{"retries":"bad"}`)},
		[]llm.ToolCall{configure("b", "report", `{"timeoutSeconds":10}`)},
	))
	if len(errs) != 1 || !strings.Contains(errs[0], "retries") {
		t.Errorf("unrelated success hid the failure: %q", errs)
	}
	errs = r.runErrors(turns(
		[]llm.ToolCall{configure("a", "report", `{"retries":"bad"}`)},
		[]llm.ToolCall{configure("b", "report", `{"retries":2}`)},
	))
	if len(errs) != 0 {
		t.Errorf("a repair of the same field is still listed: %q", errs)
	}
}

// F1: a failure is not hidden by a later failure of another field either.
func TestUnrelatedFailuresAreBothListed(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"})
	errs := r.runErrors(turns(
		[]llm.ToolCall{configure("a", "report", `{"retries":"bad"}`)},
		[]llm.ToolCall{configure("b", "report", `{"timeoutSeconds":"bad"}`)},
	))
	if len(errs) != 2 {
		t.Errorf("errors = %q, want both", errs)
	}
}

// F1: adding a sibling of the same kind does not repair another block's
// failure; the same slug or display name does.
func TestAddingASiblingDoesNotRepairAnotherBlock(t *testing.T) {
	r := newRig(t)
	add := func(id, slug, name, cfg string) llm.ToolCall {
		return fake.Call(id, "add_block", map[string]any{"kind": "logic", "slug": slug, "displayName": name, "config": json.RawMessage(cfg), "rationale": "A job."})
	}
	errs := r.runErrors(turns(
		[]llm.ToolCall{add("a", "report", "Report", `{"retries":"bad"}`)},
		[]llm.ToolCall{add("b", "cleanup", "Cleanup", `{}`)},
	))
	if len(errs) != 1 {
		t.Errorf("a sibling hid the failure: %q", errs)
	}
	errs = r.runErrors(turns(
		[]llm.ToolCall{add("a", "export", "Export", `{"retries":"bad"}`)},
		[]llm.ToolCall{add("b", "export-2", "Export", `{}`)},
	))
	if len(errs) != 0 {
		t.Errorf("the same display name under a new slug is a repair: %q", errs)
	}
}

// F2: a tool failure is still reported when the run ends on a provider error.
func TestUnrepairedErrorsSurviveAProviderError(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "nope", "slug": "x", "rationale": "Bad."})}}, nil
		}
		return nil, errors.New("upstream reset")
	})
	out, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err == nil {
		t.Fatal("the provider error was swallowed")
	}
	if out == nil || len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "nope") {
		t.Fatalf("outcome = %+v", out)
	}
}

// failingHost fails the n-th Apply with an operational error.
type failingHost struct {
	storeHost
	failAt, n int
}

func (h *failingHost) Apply(ctx context.Context, ch model.Change) (model.Result, error) {
	h.n++
	if h.n == h.failAt {
		return model.Result{}, errors.New("disk full")
	}
	return h.storeHost.Apply(ctx, ch)
}

// F3: when a later batch item hits an operational error, the items applied
// before it stay in the outcome and in the llm_call row of the turn.
func TestBatchKeepsAppliedIDsWhenALaterItemFails(t *testing.T) {
	r := newRig(t)
	prov := turns([]llm.ToolCall{fake.Call("b1", "apply_changes", map[string]any{"changes": []any{
		map[string]any{"tool": "add_block", "args": map[string]any{"kind": "users", "slug": "users", "rationale": "Sign-in."}},
		map[string]any{"tool": "add_block", "args": map[string]any{"kind": "data", "slug": "store", "rationale": "Storage."}},
	}})})
	run := r.runner(prov)
	run.Host = &failingHost{storeHost: storeHost{r.store}, failAt: 2}
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	if len(out.Applied) != 1 {
		t.Fatalf("applied = %+v", out.Applied)
	}
	calls, err := r.store.LLMCalls(context.Background(), 5)
	if err != nil || len(calls) != 1 || calls[0].ChangeID != out.Applied[0].ChangeID {
		t.Errorf("llm_call rows = %+v (%v), want one linked to %s", calls, err, out.Applied[0].ChangeID)
	}
}

// blocking answers the first turn with a tool call and then blocks until its
// context ends.
type blocking struct{ calls int }

func (b *blocking) Turn(ctx context.Context, req llm.Request, _ func(llm.Delta)) (*llm.Result, error) {
	b.calls++
	if b.calls == 1 {
		return &llm.Result{Stop: llm.StopToolCalls, ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "users", "slug": "users", "rationale": "Sign-in."})}}, nil
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("the provider call has no deadline")
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (b *blocking) Capabilities() llm.Capabilities { return llm.Capabilities{Tools: true} }

// F4: a provider call still in flight when the time budget runs out is cut
// off at the budget; the run stops with time_limit and keeps what it applied.
func TestTimeBudgetBoundsTheProviderCallInFlight(t *testing.T) {
	r := newRig(t)
	run := r.runner(&blocking{})
	run.MaxDuration = 300 * time.Millisecond
	start := time.Now()
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatalf("err = %v, want a time_limit stop", err)
	}
	if out.Stop != edit.StopTimeLimit || len(out.Applied) != 1 {
		t.Errorf("stop %s applied %d", out.Stop, len(out.Applied))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the run took %v", d)
	}
}

// F7: the done event carries the unrepaired errors, so other tabs can show
// them.
func TestDoneEventCarriesTheErrors(t *testing.T) {
	r := newRig(t)
	run := r.runner(turns([]llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "nope", "slug": "x", "rationale": "Bad."})}))
	var done *edit.Event
	run.Emit = func(e edit.Event) {
		if e.Type == edit.EventDone {
			done = &e
		}
	}
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	if done == nil || len(done.Errors) != 1 || done.Errors[0] != out.Errors[0] {
		t.Errorf("done = %+v, errors %q", done, out.Errors)
	}
}

// selectionHost records the selection the loop asks the context for.
type selectionHost struct {
	storeHost
	got [][]string
}

func (h *selectionHost) Context(ctx context.Context, p string, sel []string) (json.RawMessage, error) {
	h.got = append(h.got, sel)
	return h.storeHost.Context(ctx, p, sel)
}

// Lead answer: a prompt that continues an unfinished request gets the whole
// model, whatever is selected.
func TestContinueGetsTheWholeModelDespiteASelection(t *testing.T) {
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	h := &selectionHost{storeHost: storeHost{r.store}}
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "ok"}, nil })
	run := r.runner(prov)
	run.Host = h
	prev := &edit.Previous{Prompt: "build it", Stop: edit.StopMaxTurns}
	if _, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "continue", Session: "tab-1", Selection: []string{id}, Previous: prev}); err != nil {
		t.Fatal(err)
	}
	if len(h.got) != 1 || len(h.got[0]) != 0 {
		t.Errorf("context selection = %v, want the whole model", h.got)
	}
	if msg := prov.Requests()[0].Messages[0].Text; !strings.Contains(msg, "whole project") {
		t.Errorf("user message:\n%s", msg)
	}
	// Without an unfinished request the selection still narrows the context.
	if _, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "tighten", Session: "tab-1", Selection: []string{id}}); err != nil {
		t.Fatal(err)
	}
	if len(h.got) != 2 || len(h.got[1]) != 1 {
		t.Errorf("context selection = %v", h.got)
	}
}
