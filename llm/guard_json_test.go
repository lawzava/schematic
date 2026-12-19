package llm_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
)

// A duplicate key must not hide a value: the whole text is transmitted.
func TestGuardSeesDuplicateJSONKeys(t *testing.T) {
	g := llm.NewGuard(pw)
	cases := map[string]llm.Request{
		"args":         {Messages: []llm.Message{assistantCall(`{"x":"hu\u006eter2","x":"safe"}`)}},
		"args nested":  {Messages: []llm.Message{assistantCall(`{"a":{"x":"hu\u006eter2","x":1}}`)}},
		"json in str":  {Messages: []llm.Message{assistantCall(`{"p":"{\"x\":\"hu\\u006eter2\",\"x\":\"safe\"}"}`)}},
		"schema":       {Tools: []llm.Tool{{Name: "t", Schema: json.RawMessage(`{"default":"hu\u006eter2","default":"safe"}`)}}},
		"dup key name": {Messages: []llm.Message{assistantCall(`{"hu\u006eter2":1,"a":2}`)}},
		"raw dup":      {Messages: []llm.Message{assistantCall(`{"x":"hu\u006eter2","x":"safe"}`)}},
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			if err := g.Check(r); !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v, want ErrSecretInRequest", err)
			}
		})
	}
}

// JSON that cannot be decoded and holds escapes cannot be verified, so it is
// refused; plain invalid text is matched raw.
func TestGuardRefusesUndecodableJSONWithEscapes(t *testing.T) {
	g := llm.NewGuard(pw)
	for name, args := range map[string]string{
		"truncated":        `{"pw":"hu\u006eter2"`,
		"trailing garbage": `{"pw":"hu\u006eter2"} junk`,
		"raw secret":       `{"pw":"hunter2"`,
	} {
		t.Run(name, func(t *testing.T) {
			err := g.Check(llm.Request{Messages: []llm.Message{assistantCall(args)}})
			if !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v, want ErrSecretInRequest", err)
			}
			if strings.Contains(err.Error(), pw) || !strings.Contains(err.Error(), "message 0 tool call 0 arguments") {
				t.Fatalf("error = %q", err)
			}
		})
	}
	// Invalid but escape-free and secret-free text is allowed through.
	ok := llm.Request{Messages: []llm.Message{assistantCall(`{"pw":"fine"`)}}
	if err := g.Check(ok); err != nil {
		t.Fatalf("blocked: %v", err)
	}
}
