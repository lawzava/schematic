package logic

import (
	"context"
	"strings"
	"testing"
	"time"
)

// blowLevels is how deep the shared-reference attack nests: 2^blowLevels leaves.
const blowLevels = 30

// Review finding: string() fell back to the stock formatter for collection
// types it did not list (groupBy returns a map[any][]any). Anything that is not
// a scalar goes through the bounded encoder, and what it cannot walk is an error.
func TestExpressionStringNeverUsesTheStockFormatter(t *testing.T) {
	blow := "reduce(1.." + itoaN(blowLevels) + ", [#acc, #acc], 'x')"
	env := map[string]any{
		"input": map[string]any{
			"anyMap":  map[any]any{"k": shared(blowLevels)},
			"intKeys": map[int]any{1: shared(blowLevels)},
			"typed":   map[string][]any{"k": {shared(blowLevels)}},
			"wrapped": []map[any]any{{"k": shared(blowLevels)}},
			"pointer": func() any { v := shared(blowLevels); return &v }(),
			"strukt":  struct{ Deep any }{shared(blowLevels)},
			"chan":    make(chan int),
		},
		"trigger": map[string]any{}, "steps": map[string]any{},
	}
	for name, src := range map[string]string{
		"groupBy":        `string(groupBy([` + blow + `], 'k'))`,
		"map[any]any":    `string(input.anyMap)`,
		"map[int]any":    `string(input.intKeys)`,
		"typed map":      `string(input.typed)`,
		"slice of maps":  `string(input.wrapped)`,
		"pointer":        `string(input.pointer)`,
		"struct":         `string(input.strukt)`,
		"unsupported":    `string(input.chan)`,
		"nested in list": `string([input.anyMap])`,
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			start := time.Now()
			grew := peakGrowth(func() { _, err = evalOne(t, src, env) })
			if err == nil {
				t.Fatal("the expression was accepted")
			}
			if time.Since(start) > 5*time.Second || grew > 96<<20 {
				t.Fatalf("took %v and grew the heap by %d MiB", time.Since(start), grew>>20)
			}
		})
	}
	// Small values of the same shapes still print, as JSON.
	small := map[string]any{
		"input": map[string]any{
			"anyMap":  map[any]any{"k": []any{1, "a"}, 2: true},
			"pointer": func() any { v := []any{1}; return &v }(),
			"strukt":  struct{ Name string }{"x"},
		},
		"trigger": map[string]any{}, "steps": map[string]any{},
	}
	for src, want := range map[string]string{
		`string(input.anyMap)`:              `{"2":true,"k":[1,"a"]}`,
		`string(input.pointer)`:             `[1]`,
		`string(input.strukt)`:              `{"Name":"x"}`,
		`string(groupBy([1, 2, 3], # % 2))`: `{"0":[2],"1":[1,3]}`,
	} {
		got, err := evalOne(t, src, small)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %s", src, got, err, want)
		}
	}
}

func TestEncodeJSONWalksAnyKindUnderTheCaps(t *testing.T) {
	big := shared(blowLevels)
	for name, v := range map[string]any{
		"map[any]any":      map[any]any{"k": big},
		"pointer":          &big,
		"struct":           struct{ A any }{big},
		"slice of structs": []struct{ A any }{{big}},
	} {
		start := time.Now()
		if _, err := encodeJSON(context.Background(), v, maxEncodeBytes); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("%s: err = %v", name, err)
		}
		if time.Since(start) > 2*time.Second {
			t.Errorf("%s took %v", name, time.Since(start))
		}
	}
	// Keys of a map with mixed key types are rendered, and a key that has no
	// text form is refused.
	got, err := encodeJSON(context.Background(), map[any]any{"b": 1, 2: 2, true: 3, 1.5: 4}, maxEncodeBytes)
	if err != nil || string(got) != `{"1.5":4,"2":2,"b":1,"true":3}` {
		t.Errorf("mixed keys = %s, %v", got, err)
	}
	if _, err := encodeJSON(context.Background(), map[any]any{struct{}{}: 1}, maxEncodeBytes); err == nil {
		t.Error("a struct key was accepted")
	}
}

func itoaN(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoaN(n/10) + string(rune('0'+n%10))
}
