package jsdesc

import (
	"strings"
	"testing"
)

func TestDescribe(t *testing.T) {
	cases := []struct {
		name string
		in   Value
		want string
	}{
		{"undefined", Value{Kind: Undefined}, "undefined"},
		{"null", Value{Kind: Null}, "null"},
		{"string", Value{Kind: String, Text: "boom"}, "boom"},
		{"empty string", Value{Kind: String}, "(empty string)"},
		{"number", Value{Kind: Number, Text: "42"}, "42"},
		{"boolean", Value{Kind: Boolean, Text: "false"}, "false"},
		{"symbol", Value{Kind: Symbol}, "[symbol]"},
		{"error", Value{Kind: Object, Name: "TypeError", Message: "x is not a function"}, "TypeError: x is not a function"},
		{"error without name", Value{Kind: Object, Message: "plain"}, "plain"},
		{"plain object", Value{Kind: Object, JSON: `{"code":7}`}, `{"code":7}`},
		{"unserialisable object", Value{Kind: Object}, "[object]"},
		{"function", Value{Kind: Function}, "[function]"},
		{"unknown kind", Value{Kind: Kind(99)}, "[unknown]"},
	}
	for _, c := range cases {
		if got := Describe(c.in); got != c.want {
			t.Errorf("%s: Describe = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDescribeTruncates(t *testing.T) {
	got := Describe(Value{Kind: String, Text: strings.Repeat("a", 5000)})
	if len(got) > MaxLen+len("...") {
		t.Fatalf("len = %d", len(got))
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("no truncation mark: %q", got[len(got)-10:])
	}
}
