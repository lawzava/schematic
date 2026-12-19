package integration

import (
	"encoding/json"
	"testing"
	"time"
)

// A response number that is not a credential reaches logic as a float64, as
// json.Unmarshal would give it, so expressions can do arithmetic on it.
func TestScrubbedNumbersStayNumeric(t *testing.T) {
	sc := newScrubber([]string{"123456789"})
	if got, ok := sc.value(json.Number("42")).(float64); !ok || got != 42 {
		t.Fatalf("42 -> %#v, want float64 42", sc.value(json.Number("42")))
	}
	if got := sc.value(json.Number("1.23456789e8")); got != "[redacted]" {
		t.Fatalf("credential in another notation -> %#v", got)
	}
}

// JSON spells some floats with an exponent ("1e-7"); that spelling is checked.
func TestScrubCatchesJSONFloatSpelling(t *testing.T) {
	sc := newScrubber([]string{"1e-7"})
	if got := sc.value(json.Number("0.0000001")); got != "[redacted]" {
		t.Fatalf("0.0000001 -> %#v, want [redacted]", got)
	}
}

// A tiny number with a huge exponent must not be expanded to millions of
// digits; it is withheld.
func TestHugeExponentIsWithheldWithoutExpansion(t *testing.T) {
	sc := newScrubber([]string{"abc123"})
	done := make(chan any, 1)
	go func() { done <- sc.value(json.Number("1e500000000")) }()
	select {
	case got := <-done:
		if got != "[withheld]" {
			t.Fatalf("1e500000000 -> %#v, want [withheld]", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a huge exponent was expanded")
	}
}
