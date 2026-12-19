package model

import (
	"context"
	"errors"
	"testing"
)

// The llm_call table records why the LLM chose what it chose (section 7).
func TestAddLLMCallRoundTrip(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id, err := f.AddLLMCall(ctx, LLMCall{ChangeID: "c1,c2", Model: "gpt-x", PromptHash: "abc", Response: `{"text":"ok"}`, TokensIn: 120, TokensOut: 30})
	if err != nil {
		t.Fatal(err)
	}
	if id <= 0 {
		t.Fatalf("id = %d", id)
	}
	// A call that produced no change is still logged, with an empty change ID.
	if _, err := f.AddLLMCall(ctx, LLMCall{Model: "gpt-x", PromptHash: "def", Response: "{}"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.LLMCalls(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("calls = %d, want 2", len(got))
	}
	want := LLMCall{ID: id, ChangeID: "c1,c2", Model: "gpt-x", PromptHash: "abc", Response: `{"text":"ok"}`, TokensIn: 120, TokensOut: 30}
	if got[0] != want {
		t.Errorf("first call = %+v, want %+v", got[0], want)
	}
	if got[1].ChangeID != "" || got[1].PromptHash != "def" {
		t.Errorf("second call = %+v", got[1])
	}
}

func TestAddLLMCallRejectsIncompleteRows(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]LLMCall{
		"no model":   {PromptHash: "h", Response: "{}"},
		"no hash":    {Model: "m", Response: "{}"},
		"negative":   {Model: "m", PromptHash: "h", Response: "{}", TokensIn: -1},
		"no payload": {Model: "m", PromptHash: "h"},
	} {
		if _, err := f.AddLLMCall(context.Background(), c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}
