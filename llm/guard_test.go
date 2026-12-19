package llm_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
)

const pw = "hunter2"

func assistantCall(args string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "f", Args: json.RawMessage(args)}}}
}

// Every string that is transmitted must be checked, not only prompt text.
func TestGuardCoversEveryTransmittedField(t *testing.T) {
	g := llm.NewGuard(pw)
	base := func() llm.Request {
		return llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Text: "hi"}}}
	}
	cases := map[string]func(*llm.Request){
		"model": func(r *llm.Request) { r.Model = "gpt-" + pw },
		"tool result id": func(r *llm.Request) {
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleTool, ToolCallID: "id-" + pw, Text: "x"})
		},
		"tool call id": func(r *llm.Request) {
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: pw, Name: "f", Args: json.RawMessage(`{}`)}}})
		},
		"tool call name": func(r *llm.Request) {
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c", Name: "n" + pw, Args: json.RawMessage(`{}`)}}})
		},
		"tool name":        func(r *llm.Request) { r.Tools = []llm.Tool{{Name: "t_" + pw, Schema: json.RawMessage(`{}`)}} },
		"tool description": func(r *llm.Request) { r.Tools = []llm.Tool{{Name: "t", Description: "d " + pw}} },
		"tool schema": func(r *llm.Request) {
			r.Tools = []llm.Tool{{Name: "t", Schema: json.RawMessage(`{"type":"object","default":"` + pw + `"}`)}}
		},
		"tool choice name": func(r *llm.Request) {
			r.Tools = []llm.Tool{{Name: "t"}}
			r.ToolChoice = llm.ToolChoice{Mode: llm.ToolChoiceTool, Name: pw}
		},
		"tool choice (raw)": func(r *llm.Request) { r.ToolChoice = llm.ToolChoice{Mode: llm.ToolChoiceMode(pw)} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			r := base()
			mut(&r)
			if err := g.Check(r); !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v, want ErrSecretInRequest", err)
			}
		})
	}
}

// The guard decodes JSON before matching, so escapes cannot hide a value.
func TestGuardDecodesJSON(t *testing.T) {
	g := llm.NewGuard(pw)
	cases := map[string]llm.Request{
		"unicode escape in args": {Messages: []llm.Message{assistantCall(`{"pw":"hunter\u0032"}`)}},
		"escaped slash":          {}, // set below
		"key name":               {Messages: []llm.Message{assistantCall(`{"hunter2":1}`)}},
		"escaped key":            {Messages: []llm.Message{assistantCall(`{"hu\u006eter2":1}`)}},
		"nested array":           {Messages: []llm.Message{assistantCall(`{"a":[{"b":["x","hunter2"]}]}`)}},
		"schema unicode default": {Tools: []llm.Tool{{Name: "t", Schema: json.RawMessage(`{"type":"object","properties":{"p":{"default":"hu\u006eter2"}}}`)}}},
		"schema enum":            {Tools: []llm.Tool{{Name: "t", Schema: json.RawMessage(`{"enum":["a","hunter2"]}`)}}},
		"schema property name":   {Tools: []llm.Tool{{Name: "t", Schema: json.RawMessage(`{"properties":{"hunter2":{}}}`)}}},
	}
	cases["escaped slash"] = llm.Request{Messages: []llm.Message{assistantCall(`{"p":"x\/` + pw + `"}`)}}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			if err := g.Check(r); !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v, want ErrSecretInRequest", err)
			}
		})
	}
	// Control: nothing to find.
	ok := llm.Request{Messages: []llm.Message{assistantCall(`{"pw":"hunter3"}`)}, Tools: []llm.Tool{{Name: "t", Schema: json.RawMessage(`{"default":"fine"}`)}}}
	if err := g.Check(ok); err != nil {
		t.Fatalf("clean request blocked: %v", err)
	}
}

// An error names a location only, never the value or the field's content.
func TestGuardErrorsNameOnlyTheLocation(t *testing.T) {
	g := llm.NewGuard(pw)
	cases := map[string]struct {
		req  llm.Request
		want string
	}{
		"model":     {llm.Request{Model: "content-" + pw}, "model"},
		"system":    {llm.Request{System: "content-" + pw}, "system"},
		"message":   {llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Text: "ok"}, {Role: llm.RoleUser, Text: "content-" + pw}}}, "message 1"},
		"call args": {llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Text: "ok"}, {Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "a", Name: "f", Args: json.RawMessage(`{}`)}, {ID: "b", Name: "content-ok", Args: json.RawMessage(`{"k":"content-` + pw + `"}`)}}}}}, "message 1 tool call 1 arguments"},
		"call name": {llm.Request{Messages: []llm.Message{{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "a", Name: "content-" + pw}}}}}, "message 0 tool call 0 name"},
		"tool def":  {llm.Request{Tools: []llm.Tool{{Name: "ok"}, {Name: "content-" + pw}}}, "tool 1 name"},
		"tool desc": {llm.Request{Tools: []llm.Tool{{Name: "content-ok", Description: "content-" + pw}}}, "tool 0 description"},
		"tool schm": {llm.Request{Tools: []llm.Tool{{Name: "content-ok", Schema: json.RawMessage(`{"d":"content-` + pw + `"}`)}}}, "tool 0 schema"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := g.Check(tc.req)
			if !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v", err)
			}
			msg := err.Error()
			if strings.Contains(msg, pw) || strings.Contains(msg, "content-") {
				t.Fatalf("error discloses content: %q", msg)
			}
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("error %q does not name the location %q", msg, tc.want)
			}
		})
	}
}
