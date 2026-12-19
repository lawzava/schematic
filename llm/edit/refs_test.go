package edit_test

import (
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/llm/edit"
)

// Issue 96: the model copied the stable-ID form into a column ref. The prompt
// carries the ref's catalog description (table.column, by names) and the rule
// that refs use names, not IDs.
func TestM11SystemPromptNamesColumnRefForm(t *testing.T) {
	prompt := edit.SystemPrompt(kinds.New())
	for _, want := range []string{
		`"description":"Another column, as table.column with the names (not the IDs)`,
		"A column ref names the other column by table and column name",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
}
