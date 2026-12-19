package edit_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
)

// Issue #117: the applied list words a flow edge in execution order and names
// the parent block of an inner step.
func TestAppliedSummariesReadInFlowOrderAndNameTheParent(t *testing.T) {
	r := newRig(t)
	r.demo(guideStore, nil)
	out := r.demo(guideReport, nil)
	var all []string
	for _, a := range out.Applied {
		all = append(all, a.Summary)
	}
	more, err := r.runner(turns([]llm.ToolCall{configure("c1", "nightly-report/send-report", `{"input":{}}`)})).Run(context.Background(), edit.Request{Project: r.project, Prompt: "x", Session: "tab-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range more.Applied {
		all = append(all, a.Summary)
	}
	got := strings.Join(all, "\n")
	for _, want := range []string{
		`Connect "every-night" → "load-orders" in "nightly-report"`,
		`Connect "load-orders" → "build-report" in "nightly-report"`,
		`Connect "nightly-report" to "store" (data-api)`,
		`Add step.call block "send-report" in "nightly-report"`,
		`Configure "send-report" in "nightly-report": input`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summaries lack %q:\n%s", want, got)
		}
	}
}
