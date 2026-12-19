package edit_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/edit"
	"github.com/lawzava/schematic/llm/fake"
	"github.com/lawzava/schematic/model"
)

// F9: a later success repairs a failed configure only for the fields it
// writes; the failure stays listed while any of its fields is not written.
func TestRepairCoversEveryFailedField(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "logic", Slug: "report"})
	for name, tc := range map[string]struct {
		failed, later string
		want          int
	}{
		"partial overlap": {`{"retries":1,"timeoutSeconds":"bad"}`, `{"retries":1}`, 1},
		"full cover":      {`{"retries":1,"timeoutSeconds":"bad"}`, `{"retries":1,"timeoutSeconds":20}`, 0},
		"wider cover":     {`{"timeoutSeconds":"bad"}`, `{"retries":0,"timeoutSeconds":20}`, 0},
	} {
		errs := r.runErrors(turns(
			[]llm.ToolCall{configure("a", "report", tc.failed)},
			[]llm.ToolCall{configure("b", "report", tc.later)},
		))
		if len(errs) != tc.want {
			t.Errorf("%s: errors %q, want %d", name, errs, tc.want)
		}
	}
}

// F9: nested patches compare leaf paths; writing a parent object whole
// covers what is below it.
func TestRepairComparesNestedLeafPaths(t *testing.T) {
	r := newRig(t)
	r.write(you, model.NodeAdd{Kind: "integration", Slug: "mail", Config: []byte(`{"preset":"email"}`)})
	cfg := func(id, patch string) llm.ToolCall { return configure(id, "mail", patch) }
	errs := r.runErrors(turns(
		[]llm.ToolCall{cfg("a", `{"headers":{"X-A":"1","Host":"bad"}}`)},
		[]llm.ToolCall{cfg("b", `{"headers":{"X-A":"1"}}`)},
	))
	if len(errs) != 1 {
		t.Errorf("a sibling leaf repaired the failure: %q", errs)
	}
	errs = r.runErrors(turns(
		[]llm.ToolCall{cfg("a", `{"headers":{"X-A":"1","Host":"bad"}}`)},
		[]llm.ToolCall{cfg("b", `{"headers":{"X-A":"1","Host":null}}`)},
	))
	if len(errs) != 0 {
		t.Errorf("both leaves written, still listed: %q", errs)
	}
	// An empty object merges nothing (RFC 7386), so it repairs nothing,
	// however it is spaced.
	for _, empty := range []string{`{"headers":{}}`, `{"headers":{ }}`} {
		errs = r.runErrors(turns(
			[]llm.ToolCall{cfg("a", `{"headers":{"X-A":"1","Host":"bad"}}`)},
			[]llm.ToolCall{cfg("b", empty)},
		))
		if len(errs) != 1 {
			t.Errorf("%s repaired the failure: %q", empty, errs)
		}
	}
}

// F10: an unrelated prompt after an unfinished run keeps its selection: the
// context widens to the whole model, and the message still names the
// selected block as the person's current selection.
func TestPreviousWidensTheContextButKeepsTheSelection(t *testing.T) {
	r := newRig(t)
	users := r.write(you, model.NodeAdd{Kind: "users", Slug: "users"}).IDs[0]
	r.write(you, model.NodeAdd{Kind: "data", Slug: "store"})
	h := &selectionHost{storeHost: storeHost{r.store}}
	prov := fake.New(func(llm.Request) (*llm.Result, error) { return &llm.Result{Text: "ok"}, nil })
	run := r.runner(prov)
	run.Host = h
	prev := &edit.Previous{Prompt: "build the report", Stop: edit.StopMaxTurns}
	for i, prompt := range []string{"change this block", "continue"} {
		if _, err := run.Run(context.Background(), edit.Request{Project: r.project, Prompt: prompt, Session: "tab-1", Selection: []string{users}, Previous: prev}); err != nil {
			t.Fatal(err)
		}
		if len(h.got[i]) != 0 {
			t.Errorf("%s: context selection = %v, want the whole model", prompt, h.got[i])
		}
		msg := prov.Requests()[i].Messages[0].Text
		for _, want := range []string{`"slug":"store"`, "currently selected: " + users, "Request: " + prompt, "build the report"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: message lacks %q:\n%s", prompt, want, msg)
			}
		}
	}
}
