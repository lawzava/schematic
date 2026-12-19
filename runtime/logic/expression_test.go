package logic

import (
	"strings"
	"testing"
	"time"
)

func evalOne(t *testing.T, src string, env map[string]any) (any, error) {
	t.Helper()
	p, err := compileExpr(src)
	if err != nil {
		return nil, err
	}
	return p.eval(env)
}

func TestExpressionEvaluatesOverInputTriggerAndSteps(t *testing.T) {
	env := map[string]any{
		"input":   map[string]any{"qty": 3.0, "name": "Ada", "tags": []any{"a", "b"}},
		"trigger": map[string]any{"method": "GET"},
		"steps":   map[string]any{"load": map[string]any{"total": 10.0}},
	}
	for src, want := range map[string]any{
		`input.qty * 2`:                   6.0,
		`upper(input.name)`:               "ADA",
		`len(input.tags)`:                 2,
		`trigger.method == "GET"`:         true,
		`steps["load"].total + 1`:         11.0,
		`input.missing ?? "fallback"`:     "fallback",
		`input.qty > 2 ? "big" : "small"`: "big",
	} {
		got, err := evalOne(t, src, env)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
}

// M4.2: the expression sandbox exposes data only. It has no way to reach the
// process, the file system, the network or the clock, and it cannot change the
// data it reads.
func TestExpressionSandboxRefusesSideEffects(t *testing.T) {
	env := map[string]any{"input": map[string]any{"list": []any{1.0, 2.0}, "name": "x"}, "trigger": map[string]any{}, "steps": map[string]any{}}
	for _, src := range []string{
		`os.Exit(1)`,                 // no packages
		`exec("ls")`,                 // no host function
		`now()`,                      // no clock
		`date("2026-01-01")`,         // no clock helpers
		`input.name.Close()`,         // no methods on values
		`$env.os`,                    // $env holds only the exposed variables
		`getenv("HOME")`,             // no environment
		`input.list[0] = 5`,          // no assignment
		`(input.list = [])`,          // no assignment
		`reflect(input)`,             // no reflection
		`fromJSON("{") `,             // json helpers are not exposed
		`toJSON(input)`,              // json helpers are not exposed
		`readFile("/etc/passwd")`,    // no file system
		`http("http://127.0.0.1:1")`, // no network
		`1 +`,                        // syntax error
	} {
		if _, err := evalOne(t, src, env); err == nil {
			t.Errorf("%q was accepted", src)
		}
	}
	// Variables outside the three roots do not exist.
	if _, err := evalOne(t, `secret`, env); err == nil {
		t.Error("an unknown variable was accepted")
	}
	if env["input"].(map[string]any)["name"] != "x" {
		t.Error("the input was modified")
	}
}

func TestExpressionIsBounded(t *testing.T) {
	env := map[string]any{"input": map[string]any{}, "trigger": map[string]any{}, "steps": map[string]any{}}
	for _, src := range []string{
		`len(1..100000000)`,
		`len(repeat("ab", 100000000))`,
		`len(map(1..1000000, map(1..1000000, #)))`,
		strings.Repeat("1 + ", 5000) + "1",
	} {
		done := make(chan error, 1)
		go func() { _, err := evalOne(t, src, env); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%.40q was accepted", src)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%.40q did not stop", src)
		}
	}
}
