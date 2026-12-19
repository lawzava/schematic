package logic

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// shared builds a value that is 30 steps of memory and 2^30 leaves of JSON.
func shared(levels int) any {
	var v any = "x"
	for i := 0; i < levels; i++ {
		v = []any{v, v}
	}
	return v
}

func TestEncodeJSONMatchesStandardLibrary(t *testing.T) {
	doc := map[string]any{
		"b": []any{1, 2.5, "é<>& ", nil, true, map[string]any{"z": int64(7), "a": json.Number("3")}},
		"a": []string{"x", "y"},
		"c": map[string]string{"k": "v"},
		"d": "line\nbreak \"quoted\"",
	}
	got, err := encodeJSON(context.Background(), doc, maxEncodeBytes)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(doc)
	if string(got) != string(want) {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestEncodeJSONIsBounded(t *testing.T) {
	start := time.Now()
	var err error
	grew := peakGrowth(func() { _, err = encodeJSON(context.Background(), shared(30), maxEncodeBytes) })
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 2*time.Second || grew > 32<<20 {
		t.Fatalf("took %v and grew the heap by %d MiB", time.Since(start), grew>>20)
	}
	// A long string, a deep list and a cancelled context are refused too.
	if _, err := encodeJSON(context.Background(), strings.Repeat("a", maxEncodeBytes), maxEncodeBytes); err == nil {
		t.Error("a string at the cap, plus quotes, was accepted")
	}
	deep := any("x")
	for i := 0; i < maxEncodeDepth+5; i++ {
		deep = []any{deep}
	}
	if _, err := encodeJSON(context.Background(), deep, maxEncodeBytes); err == nil || !strings.Contains(err.Error(), "deeply") {
		t.Errorf("deep list: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := encodeJSON(ctx, make([]any, 5000), maxEncodeBytes); err == nil {
		t.Error("a cancelled context was ignored")
	}
	for _, bad := range []any{make(chan int), func() {}} {
		if _, err := encodeJSON(context.Background(), bad, maxEncodeBytes); err == nil {
			t.Errorf("%T was accepted", bad)
		}
	}
}

func TestHeaderText(t *testing.T) {
	ctx := context.Background()
	for in, want := range map[string]any{"": nil, "abc": "abc", "5": 5, "1.5": 1.5, "true": true, "[1,2]": []any{1, 2}} {
		if got, err := headerText(ctx, in2(want)); err != nil || got != in {
			t.Errorf("headerText(%v) = %q, %v; want %q", want, got, err, in)
		}
	}
	if _, err := headerText(ctx, strings.Repeat("a", maxHeaderBytes+1)); err == nil {
		t.Error("a long header was accepted")
	}
	if _, err := headerText(ctx, shared(30)); err == nil {
		t.Error("a shared structure was accepted")
	}
}

func in2(v any) any { return v }

// Builtins that walk a whole value (string, flatten) are bounded like the
// serializer: they fail fast on a shared structure instead of expanding it.
func TestExpressionWholeValueBuiltinsAreBounded(t *testing.T) {
	env := map[string]any{"input": map[string]any{}, "trigger": map[string]any{}, "steps": map[string]any{}}
	blow := `reduce(1..30, [#acc, #acc], 'x')`
	for _, src := range []string{`string(` + blow + `)`, `len(flatten(` + blow + `))`} {
		var err error
		start := time.Now()
		grew := peakGrowth(func() { _, err = evalOne(t, src, env) })
		if err == nil {
			t.Errorf("%s was accepted", src)
			continue
		}
		if time.Since(start) > 5*time.Second || grew > 96<<20 {
			t.Errorf("%s took %v and grew the heap by %d MiB", src, time.Since(start), grew>>20)
		}
	}
	for src, want := range map[string]any{
		`string(12)`:                  "12",
		`string("a")`:                 "a",
		`string(true)`:                "true",
		`string([1, 2])`:              "[1,2]",
		`len(flatten([[1, [2]], 3]))`: 3,
	} {
		if got, err := evalOne(t, src, env); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
}
