package logic

import (
	"slices"
	"testing"

	"github.com/lawzava/schematic/internal/logicexpr"
)

// Issue #77: the runtime and the edit-time check share one configuration. The
// runtime guards exactly the functions the shared rewrite passes the budget to,
// and it accepts and refuses the same expressions as the check.
func TestM42RuntimeUsesSharedExpressionConfig(t *testing.T) {
	var names []string
	for name := range guards {
		names = append(names, name)
	}
	slices.Sort(names)
	want := slices.Clone(logicexpr.Guarded)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("runtime guards %v, shared guarded names %v", names, want)
	}
	for _, src := range []string{
		`input.qty * 2`, `upper(trigger.params.id) + "!"`, `input.(`, `now()`, `repeat("a", 3)`,
		`input.name matches input.p`, `1 + "a"`, `filter(input.list, # > 1)`,
	} {
		_, runErr := compileExpr(src)
		checkErr := logicexpr.Check(src)
		if (runErr == nil) != (checkErr == nil) || (runErr != nil && runErr.Error() != checkErr.Error()) {
			t.Errorf("%s: runtime %v, check %v", src, runErr, checkErr)
		}
	}
}
