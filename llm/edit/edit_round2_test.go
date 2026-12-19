package edit_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// Codex finding 1: a provider that echoes a stored secret in its text or in a
// tool call must not get it into events, the outcome, notes or the next turn.
func TestProviderOutputCarryingASecretIsNeverStoredOrSent(t *testing.T) {
	secret := "tok-" + "ABCDEFGH12345678"
	r := newRig(t)
	id := r.write(you, model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		switch fake.Stage(req) {
		case 0:
			return &llm.Result{
				// The secret straddles the fake's 24-rune stream chunks.
				Text: "padding padding pad " + secret + " done",
				ToolCalls: []llm.ToolCall{fake.Call("n1", "add_note", map[string]any{
					"block": "users", "body": "the token is " + secret, "rationale": "Leave context."})},
			}, nil
		}
		return &llm.Result{Text: "final " + secret}, nil
	})
	guard := llm.NewGuard(secret)
	run := r.runner(llm.Guarded(prov, guard))
	run.Guard, run.Secrets = guard, []llm.Secret{llm.Secret(secret)}
	var events []edit.Event
	run.Emit = func(e edit.Event) { events = append(events, e) }

	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "leave a note", Session: "tab-1"})
	if err != nil {
		t.Fatalf("run: %v (the history must not carry the secret into the next turn)", err)
	}
	if len(prov.Requests()) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(prov.Requests()))
	}
	notes, err := r.store.Notes(context.Background(), id)
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes = %+v (%v): a tool call with a secret was applied", notes, err)
	}
	if len(out.Applied) != 0 {
		t.Errorf("applied = %+v", out.Applied)
	}
	fb := fake.ToolResults(prov.Requests()[1])
	if len(fb) != 1 || !fb[0].IsError || !strings.Contains(fb[0].Text, "secret") {
		t.Errorf("tool result = %+v, want an error that names a secret", fb)
	}
	var stream strings.Builder
	for _, e := range events {
		if e.Type == edit.EventText {
			stream.WriteString(e.Text)
		}
	}
	if !strings.Contains(stream.String(), "[REDACTED]") || !strings.Contains(stream.String(), "padding padding pad") {
		t.Errorf("streamed text = %q, want the secret replaced", stream.String())
	}
	all, _ := json.Marshal(struct {
		Out    *edit.Outcome
		Events []edit.Event
		Reqs   []llm.Request
	}{out, events, prov.Requests()})
	calls, _ := r.store.LLMCalls(context.Background(), 20)
	for _, c := range calls {
		all = append(all, c.Response...)
	}
	recs, _ := r.store.Timeline(context.Background(), r.project, 0, 100)
	for _, rec := range recs {
		all = append(all, rec.Payload...)
	}
	// The user message and the model context never held it; the second request
	// must not hold it in the history either.
	if strings.Contains(string(all), secret) {
		t.Errorf("the secret reached the outcome, events, a request, llm_call or the op log")
	}
	if !strings.Contains(out.Text, "[REDACTED]") {
		t.Errorf("outcome text = %q", out.Text)
	}
}

// Codex finding 4: every provider call that was made has an llm_call row,
// failed ones included. A call the guard refused was never made.
func TestFailedProviderCallsAreLogged(t *testing.T) {
	r := newRig(t)
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		if fake.Stage(req) == 0 {
			return &llm.Result{ToolCalls: []llm.ToolCall{fake.Call("a", "add_block", map[string]any{"kind": "users", "slug": "users", "rationale": "Sign-in."})},
				Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}, nil
		}
		return nil, llm.NewUsageLimitError("insufficient_quota", "limit reached", "req-9")
	})
	_, err := r.runner(prov).Run(context.Background(), edit.Request{Project: r.project, Prompt: "add sign-in", Session: "tab-1"})
	if !errors.Is(err, llm.ErrUsageLimit) {
		t.Fatalf("err = %v", err)
	}
	calls, _ := r.store.LLMCalls(context.Background(), 10)
	if len(calls) != 2 {
		t.Fatalf("llm_call rows = %d, want 2 (one per provider call, the failed one too)", len(calls))
	}
	failed := calls[1]
	if failed.Model != "fake-model" || failed.PromptHash == "" || failed.TokensIn != 0 || failed.TokensOut != 0 || failed.ChangeID != "" ||
		!strings.Contains(failed.Response, "usage limit") {
		t.Errorf("failed call row = %+v", failed)
	}
	if calls[0].PromptHash == failed.PromptHash {
		t.Error("the two calls share a prompt hash")
	}
}

func TestRefreshedRetryIsLoggedAsItsOwnCall(t *testing.T) {
	r := newRig(t)
	n := 0
	prov := fake.New(func(req llm.Request) (*llm.Result, error) {
		n++
		if n == 1 {
			return nil, llm.NewAPIError(401, "invalid_token", "", "", "expired", "req-1")
		}
		return &llm.Result{Text: "ok", Usage: llm.Usage{InputTokens: 7, OutputTokens: 2}}, nil
	})
	run := r.runner(prov)
	refreshes := 0
	run.Refresh = func(_ context.Context, err error) (bool, error) {
		var ae *llm.APIError
		if errors.As(err, &ae) && ae.Status == 401 {
			refreshes++
			return true, nil
		}
		return false, nil
	}
	out, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"})
	if err != nil || out.Text != "ok" {
		t.Fatalf("run: %v %+v", err, out)
	}
	calls, _ := r.store.LLMCalls(context.Background(), 10)
	if refreshes != 1 || len(prov.Requests()) != 2 || len(calls) != 2 {
		t.Fatalf("refreshes %d, provider calls %d, rows %d; want 1, 2, 2", refreshes, len(prov.Requests()), len(calls))
	}
	if calls[0].TokensIn != 0 || !strings.Contains(calls[0].Response, "401") || calls[1].TokensIn != 7 {
		t.Errorf("rows = %+v", calls)
	}
	// A second 401 in a row is not retried again.
	n = -10
	prov2 := fake.New(func(llm.Request) (*llm.Result, error) { return nil, llm.NewAPIError(401, "", "", "", "no", "r") })
	run = r.runner(prov2)
	run.Refresh = func(context.Context, error) (bool, error) { return true, nil }
	if _, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: "hello", Session: "tab-1"}); err == nil {
		t.Error("a persistent 401 should end the run with the error")
	}
	if got := len(prov2.Requests()); got != 2 {
		t.Errorf("provider calls after a persistent 401 = %d, want 2", got)
	}
}

// Codex finding 8 (server side): a proposal field whose proposed value equals
// the current one changes nothing and is dropped from the view.
func TestChangedFieldsDropsNoOps(t *testing.T) {
	fields := []edit.FieldView{
		{Path: "/retries", Current: json.RawMessage(`1`), Proposed: json.RawMessage(`1`)},
		{Path: "/timeoutSeconds", Current: json.RawMessage(`45`), Proposed: json.RawMessage(`10`)},
		{Path: "/o", Current: json.RawMessage(`{"a":1,"b":2}`), Proposed: json.RawMessage(`{"b":2,"a":1}`)},
		{Path: "/unknown", Current: json.RawMessage(`5`)},
	}
	got := edit.ChangedFields(fields)
	if len(got) != 2 || got[0].Path != "/timeoutSeconds" || got[1].Path != "/unknown" {
		t.Errorf("changed = %+v", got)
	}
}
