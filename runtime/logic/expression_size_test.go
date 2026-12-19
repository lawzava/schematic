package logic

import (
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// bigN is the length of the attacker's string in the replace case.
const bigN = 100_000

// peakGrowth runs f and returns how far the heap grew above where it started,
// at its highest point, in bytes. It samples, so it is a floor, but an attack
// that allocates gigabytes cannot hide from it.
func peakGrowth(f func()) uint64 {
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var mu sync.Mutex
	peak := base.HeapAlloc
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			mu.Lock()
			peak = max(peak, m.HeapAlloc)
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-done
	mu.Lock()
	defer mu.Unlock()
	return peak - base.HeapAlloc
}

func bodyEnv(s string) map[string]any {
	return map[string]any{"input": map[string]any{"s": s, "body": map[string]any{"s": s}}, "trigger": map[string]any{}, "steps": map[string]any{}}
}

// Review finding: builtins that build bigger values than they read must check
// the size before they allocate. Each case fails fast with a budget error, or
// is refused outright, and the heap stays small.
func TestExpressionBuiltinsCannotBuildHugeValues(t *testing.T) {
	big := strings.Repeat("a", bigN)
	half := strings.Repeat("b", 500_000)
	for name, c := range map[string]struct {
		src    string
		env    map[string]any
		budget bool // the error must be a budget error, not a refusal
	}{
		"replace with itself":     {`replace(input.body.s, "a", input.body.s)`, bodyEnv(big), true},
		"replace on empty needle": {`replace(input.body.s, "", input.body.s)`, bodyEnv(big), true},
		"repeat with a count":     {`repeat("ab", 100000000)`, bodyEnv("x"), false},
		"repeat of a big string":  {`repeat(input.s, 1000000)`, bodyEnv(big), false},
		"concat doubling":         {`reduce(1..60, #acc + #acc, input.body.s)`, bodyEnv(strings.Repeat("c", 1000)), true},
		"concat inside map":       {`map(1..100000, input.s + input.s)`, bodyEnv(half), true},
		"concat of a big list":    {`len(map(1..100000, input.s + "x"))`, bodyEnv(half), true},
		"join with a long glue":   {`join(map(1..1000, input.s), input.s)`, bodyEnv(half), true},
		"split into characters":   {`len(split(input.s, ""))`, bodyEnv(strings.Repeat("d", 1<<20+1)), true},
		"upper in a loop":         {`map(1..100000, upper(input.s))`, bodyEnv(half), true},
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			start := time.Now()
			grew := peakGrowth(func() { _, err = evalOne(t, c.src, c.env) })
			if err == nil {
				t.Fatal("the expression was accepted")
			}
			if c.budget && !strings.Contains(err.Error(), "budget") {
				t.Fatalf("err = %v, want a budget error", err)
			}
			if time.Since(start) > 5*time.Second {
				t.Fatalf("took %v to fail", time.Since(start))
			}
			if grew > 96<<20 {
				t.Fatalf("the heap grew by %d MiB", grew>>20)
			}
		})
	}
}

func TestExpressionStringBuiltinsStillWork(t *testing.T) {
	env := map[string]any{"input": map[string]any{"s": "banana", "parts": []any{"a", "b", "c"}}, "trigger": map[string]any{}, "steps": map[string]any{}}
	for src, want := range map[string]any{
		`replace(input.s, "an", "AN")`:  "bANANa",
		`replace(input.s, "a", "o", 2)`: "bonona",
		`join(input.parts, "-")`:        "a-b-c",
		`join(input.parts)`:             "abc",
		`len(split(input.s, "n"))`:      3,
		`split(input.s, "n", 2)[1]`:     "ana",
		`input.s + "!" + input.s`:       "banana!banana",
		`upper(input.s) + lower("X")`:   "BANANAx",
		`trim("  x ")`:                  "x",
		`hasPrefix(input.s, "ban")`:     true,
		`indexOf(input.s, "n")`:         2,
		`concat(input.parts, ["d"])[3]`: "d",
		`2 in [1, 2]`:                   true,
		`1 + 2 * 3`:                     7,
		`"ab" matches "^a"`:             true,
		`map(input.parts, # + "1")[2]`:  "c1",
		`reduce(1..4, #acc + #, 0)`:     10,
	} {
		got, err := evalOne(t, src, env)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
	// A pattern taken from data would be compiled at run time: refused.
	if _, err := evalOne(t, `"ab" matches input.s`, env); err == nil {
		t.Error("a pattern from data was accepted")
	}
}
