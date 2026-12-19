package llm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
)

const fakeKey = "sk-test-" + "0123" + "4567" + "89ab" + "cdef"

// M12: a secret never reaches a log line, an error string or fmt output.
func TestSecretRedacts(t *testing.T) {
	s := llm.Secret(fakeKey)
	type cfg struct {
		Name string
		Key  llm.Secret
	}
	c := cfg{Name: "x", Key: s}

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	log.Info("cfg", "key", s, "cfg", c, "ptr", &c)
	jl := slog.New(slog.NewJSONHandler(&logs, nil))
	jl.Info("cfg", "key", s, "cfg", c)

	js, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	outputs := []string{
		logs.String(),
		string(js),
		fmt.Sprintf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s),
		fmt.Sprintf("%v %+v %#v", c, c, c),
		fmt.Sprintf("%v %+v %#v", &c, &c, &c),
		s.String(),
		fmt.Errorf("wrapped: %w", errors.New(s.String())).Error(),
	}
	for i, out := range outputs {
		if strings.Contains(out, fakeKey) || strings.Contains(out, fakeKey[3:10]) {
			t.Errorf("output %d leaks the secret: %s", i, out)
		}
	}
	if s.Reveal() != fakeKey {
		t.Errorf("Reveal() = %q", s.Reveal())
	}
	if llm.Secret("").String() != "" {
		t.Errorf("empty secret should print empty, got %q", llm.Secret("").String())
	}
}

func TestSecretIsNotPersistedByJSON(t *testing.T) {
	// A config saved to disk loses the value instead of storing it.
	b, _ := json.Marshal(struct{ K llm.Secret }{llm.Secret(fakeKey)})
	var back struct{ K llm.Secret }
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.K.Reveal() == fakeKey {
		t.Fatal("secret survived a JSON round trip")
	}
}

func TestGuardBlocksSecretsEverywhere(t *testing.T) {
	g := llm.NewGuard("hunter2-secret", "", "second/\"quoted\"")
	base := func() llm.Request {
		return llm.Request{
			Model:    "m",
			System:   "be helpful",
			Messages: []llm.Message{{Role: llm.RoleUser, Text: "hello"}},
		}
	}
	if err := g.Check(base()); err != nil {
		t.Fatalf("clean request blocked: %v", err)
	}
	call := func(args string) llm.Message {
		return llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "1", Name: "f", Args: json.RawMessage(args)}}}
	}
	cases := map[string]func(*llm.Request){
		"system": func(r *llm.Request) { r.System = "key is hunter2-secret ok" },
		"user":   func(r *llm.Request) { r.Messages[0].Text = "use hunter2-secret" },
		"assistant": func(r *llm.Request) {
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleAssistant, Text: "hunter2-secret"})
		},
		"tool args": func(r *llm.Request) { r.Messages = append(r.Messages, call(`{"k":"hunter2-secret"}`)) },
		"tool result": func(r *llm.Request) {
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleTool, ToolCallID: "1", Text: "got hunter2-secret"})
		},
		"tool desc": func(r *llm.Request) {
			r.Tools = []llm.Tool{{Name: "f", Description: "hunter2-secret", Schema: json.RawMessage(`{}`)}}
		},
		"json escaped": func(r *llm.Request) { r.Messages = append(r.Messages, call(`{"k":"second/\"quoted\""}`)) },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			r := base()
			mut(&r)
			err := g.Check(r)
			if !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v, want ErrSecretInRequest", err)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error leaks the secret: %v", err)
			}
		})
	}
}

type spyProvider struct{ calls int }

func (p *spyProvider) Turn(context.Context, llm.Request, func(llm.Delta)) (*llm.Result, error) {
	p.calls++
	return &llm.Result{Text: "ok"}, nil
}
func (p *spyProvider) Capabilities() llm.Capabilities { return llm.Capabilities{} }

func TestGuardedProviderSkipsInnerOnSecret(t *testing.T) {
	spy := &spyProvider{}
	p := llm.Guarded(spy, llm.NewGuard("topsecret1"))
	_, err := p.Turn(context.Background(), llm.Request{System: "topsecret1"}, nil)
	if !errors.Is(err, llm.ErrSecretInRequest) || spy.calls != 0 {
		t.Fatalf("err = %v, calls = %d", err, spy.calls)
	}
	if _, err := p.Turn(context.Background(), llm.Request{System: "fine"}, nil); err != nil || spy.calls != 1 {
		t.Fatalf("err = %v, calls = %d", err, spy.calls)
	}
}

func TestCapabilitiesApplyDropsUnsupported(t *testing.T) {
	temp := 0.2
	req := llm.Request{Temperature: &temp, MaxOutputTokens: 100}
	got, err := llm.Capabilities{}.Apply(req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Temperature != nil || got.MaxOutputTokens != 0 {
		t.Fatalf("unsupported parameters kept: %+v", got)
	}
	if req.Temperature == nil || req.MaxOutputTokens != 100 {
		t.Fatal("Apply mutated its argument")
	}
	got, err = llm.Capabilities{Temperature: true, MaxOutputTokens: true}.Apply(req)
	if err != nil || got.Temperature == nil || got.MaxOutputTokens != 100 {
		t.Fatalf("supported parameters dropped: %+v %v", got, err)
	}
	_, err = llm.Capabilities{}.Apply(llm.Request{Tools: []llm.Tool{{Name: "f"}}})
	if !errors.Is(err, llm.ErrUnsupported) {
		t.Fatalf("tools on a no-tools provider: err = %v", err)
	}
}

func TestUsageLimitErrorIsTyped(t *testing.T) {
	var err error = &llm.UsageLimitError{Code: "subscription_sharing_usage_limit_exceeded", Message: "limit", RequestID: "req_1"}
	err = fmt.Errorf("turn: %w", err)
	if !errors.Is(err, llm.ErrUsageLimit) {
		t.Fatal("errors.Is(ErrUsageLimit) = false")
	}
	var ul *llm.UsageLimitError
	if !errors.As(err, &ul) || ul.RequestID != "req_1" {
		t.Fatalf("errors.As failed: %v", ul)
	}
}

func TestUsageAdd(t *testing.T) {
	a := llm.Usage{InputTokens: 1, OutputTokens: 2}
	b := a.Add(llm.Usage{InputTokens: 3, OutputTokens: 4, CachedInputTokens: 1})
	if b.InputTokens != 4 || b.OutputTokens != 6 || b.CachedInputTokens != 1 || b.Total() != 10 {
		t.Fatalf("%+v", b)
	}
}

func TestRedactStrings(t *testing.T) {
	got := llm.Redact("bad key "+fakeKey+" here", llm.Secret(fakeKey))
	if strings.Contains(got, fakeKey) {
		t.Fatalf("Redact left the key: %s", got)
	}
}
