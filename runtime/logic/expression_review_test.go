package logic

import (
	"strings"
	"testing"
	"time"
)

// Review finding: nested predicates over a large list ran about 1e12 steps and
// nothing could stop them. An evaluation has an operation budget.
func TestExpressionOperationBudget(t *testing.T) {
	items := make([]any, 1000)
	for i := range items {
		items[i] = 0.0
	}
	env := map[string]any{"input": map[string]any{"items": items}, "trigger": map[string]any{}, "steps": map[string]any{}}
	src := `all(input.items, all(input.items, all(input.items, all(input.items, # == 0))))`
	done := make(chan error, 1)
	go func() { _, err := evalOne(t, src, env); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "budget") {
			t.Fatalf("err = %v, want a budget error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the expression kept running")
	}
	// A reasonable use stays well inside the budget.
	got, err := evalOne(t, `all(input.items, # == 0)`, env)
	if err != nil || got != true {
		t.Fatalf("one pass = %v, %v", got, err)
	}
}

// Review finding: errors reach run records and the runs endpoint, so they must
// not repeat the expression or the values in it.
func TestExpressionErrorsHideSourceAndLiterals(t *testing.T) {
	secret := "sk-" + "live-SENTINEL"
	env := map[string]any{"input": map[string]any{}, "trigger": map[string]any{}, "steps": map[string]any{}}
	for _, src := range []string{
		`int("` + secret + `")`,            // runtime error
		`"` + secret + `" * 2`,             // type error
		`"` + secret + `" +`,               // syntax error
		`unknownName("` + secret + `")`,    // unknown function
		`input.a.b.c["` + secret + `"]`,    // nil access
		`split("` + secret + `", 1, 2, 3)`, // wrong arguments
	} {
		_, err := evalOne(t, src, env)
		if err == nil {
			t.Errorf("%.30q was accepted", src)
			continue
		}
		if strings.Contains(err.Error(), "SENTINEL") || strings.Contains(err.Error(), "sk-") || strings.Contains(err.Error(), "int(") {
			t.Errorf("%.30q: the error repeats the expression: %v", src, err)
		}
	}
}
