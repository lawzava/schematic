package llm_test

import (
	"errors"
	"testing"

	"github.com/lawzava/schematic/llm"
)

// An undecodable nested JSON string must not hide an escaped value.
func TestGuardNestedUndecodableAndEscapedValues(t *testing.T) {
	g := llm.NewGuard(pw)
	cases := map[string]string{
		// outer JSON valid; inner string fails to decode at "!"
		"nested undecodable": `{"p":"{!\"pw\":\"hu\\u006eter2\"}"}`,
		// the string value itself still holds a JSON escape after decoding
		"double escaped": `{"p":"hu\\u006eter2"}`,
		"triple escaped": `{"p":"hu\\\\u006eter2"}`,
		"escaped quote":  `{"p":"x\\nhu\\u006eter2"}`,
		"nested twice":   `{"p":"{\"q\":\"{\\\"r\\\":\\\"hu\\\\u006eter2\\\"}\"}"}`,
		"surrogate-free": `{"hu\\u006eter2":1}`,
		// needs five unescape passes, one more than the guard decodes; a
		// plain string must still be refused as unverifiable
		"five passes":     `{"p":"hu\\u005cu005cu005cu005cu006eter2"}`,
		"five passes key": `{"hu\\u005cu005cu005cu005cu006eter2":1}`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			err := g.Check(llm.Request{Messages: []llm.Message{assistantCall(args)}})
			if !errors.Is(err, llm.ErrSecretInRequest) {
				t.Fatalf("err = %v, want ErrSecretInRequest", err)
			}
		})
	}
}

// Backslashes alone are not suspicious.
func TestGuardAllowsBenignBackslashes(t *testing.T) {
	g := llm.NewGuard(pw)
	for name, args := range map[string]string{
		"windows path":  `{"path":"C:\\Users\\bob\\file.txt"}`,
		"regex":         `{"re":"\\d+\\s*\\n"}`,
		"escaped quote": `{"s":"say \"hi\""}`,
		"nested json":   `{"p":"{\"a\":\"b\\\\c\"}"}`,
		"unicode":       `{"s":"caf\u00e9 \u4e16\u754c"}`,
		// Strings that start like JSON but are not, with backslashes: a
		// regex character class and a brace template must not be refused.
		"bracket regex": `{"re":"[a-z]\\d+"}`,
		"brace text":    `{"t":"{name} \\n {id}"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := g.Check(llm.Request{Messages: []llm.Message{assistantCall(args)}}); err != nil {
				t.Fatalf("blocked: %v", err)
			}
		})
	}
}
