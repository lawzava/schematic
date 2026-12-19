package logicexpr_test

import (
	"strings"
	"testing"

	"github.com/lawzava/schematic/internal/logicexpr"
)

func TestCheckAcceptsTheRuntimeVocabulary(t *testing.T) {
	for _, src := range []string{
		`input.qty * 2`,
		`trigger.params.id`,
		`steps.load.rows[0].item ?? "none"`,
		`upper(input.name) + "!"`,
		`join(split(input.name, " "), "-")`,
		`any(input.tags, # == "x")`,
		`input.name matches "^a"`,
	} {
		if err := logicexpr.Check(src); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
}

func TestCheckRefusesWithPositionOnly(t *testing.T) {
	for src, want := range map[string]string{
		`input.(`:                       "invalid expression at 1:",
		`now()`:                         "invalid expression",
		`repeat("a", 2)`:                "invalid expression",
		`os.Getenv("HOME")`:             "invalid expression",
		`unknown.x`:                     "invalid expression",
		`input.a matches input.b`:       "matches needs a pattern written in the expression",
		strings.Repeat("1+", 300) + "1": "invalid expression",
		strings.Repeat(" ", logicexpr.MaxSource+1): "longer than",
	} {
		err := logicexpr.Check(src)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.40s: %v, want %q", src, err, want)
			continue
		}
		if len(src) > 3 && strings.Contains(err.Error(), strings.TrimSpace(src)) && strings.TrimSpace(src) != "" {
			t.Errorf("%.40s: message repeats the source: %v", src, err)
		}
	}
}

func TestCompileNeedsEveryImplementation(t *testing.T) {
	if _, err := logicexpr.Compile(`1`, map[string]logicexpr.Func{}); err == nil {
		t.Fatal("compile without implementations succeeded")
	}
}
