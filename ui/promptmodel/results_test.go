package promptmodel

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The tables of a data block as the issue #116 walkthrough had them: a person
// renamed customers.full_name to name; the LLM wants it back and adds
// orders.created_at.
const (
	tablesNow = `[{"id":"t-c","name":"customers","indexes":[],"columns":[
		{"id":"c-id","name":"id","type":"text","nullable":false,"primary":true},
		{"id":"c-fn","name":"name","type":"text","nullable":true}]},
		{"id":"t-o","name":"orders","indexes":[],"columns":[{"id":"o-id","name":"id","type":"text","primary":true}]}]`
	tablesProposed = `[{"id":"t-c","name":"customers","indexes":[],"columns":[
		{"id":"c-id","name":"id","type":"text","nullable":false,"primary":true},
		{"id":"c-fn","name":"full_name","type":"text","nullable":true}]},
		{"id":"t-o","name":"orders","indexes":[],"columns":[{"id":"o-id","name":"id","type":"text","primary":true},
		{"id":"o-ca","name":"created_at","type":"text","nullable":false}]}]`
)

func lines(d []DiffLine) []string {
	out := make([]string, len(d))
	for i, l := range d {
		out[i] = l.Name + ": " + l.Change
	}
	return out
}

// M3 / issue #116 (b): a proposal on a JSON array shows the leaves that
// differ, named by the items' names, not two copies of the same truncated
// prefix.
func TestM3ProposalDiffNamesTheChangedLeaves(t *testing.T) {
	f := Field{Block: "store", Path: "/tables", Source: "user", Current: json.RawMessage(tablesNow), Proposed: json.RawMessage(tablesProposed)}
	got := lines(f.Diff(8))
	want := []string{
		`store: tables › customers › columns › name › name: "name" → "full_name"`,
		`store: tables › orders › columns › created_at: added {"id":"o-ca","name":"created_at","nullable":false,"type":"text"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("diff =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDiffOfScalarsIsOneLine(t *testing.T) {
	f := Field{Block: "report", Path: "/retries", Current: json.RawMessage(`3`), Proposed: json.RawMessage(`1`)}
	if got := lines(f.Diff(8)); len(got) != 1 || got[0] != "report: retries: 3 → 1" {
		t.Errorf("diff = %q", got)
	}
	f = Field{Block: "report", Path: "/retries", Current: json.RawMessage(`3`), Proposed: json.RawMessage(`null`)}
	if got := lines(f.Diff(8)); len(got) != 1 || got[0] != "report: retries: 3 → removed" {
		t.Errorf("removal = %q", got)
	}
	f = Field{Block: "report", Path: "/retries", Proposed: json.RawMessage(`2`)}
	if got := lines(f.Diff(8)); len(got) != 1 || got[0] != "report: retries: unset → 2" {
		t.Errorf("new field = %q", got)
	}
}

func TestDiffRemovedItemAndIndexFallback(t *testing.T) {
	f := Field{Path: "/tags", Current: json.RawMessage(`["a","b","c"]`), Proposed: json.RawMessage(`["a","x","c"]`)}
	if got := lines(f.Diff(8)); len(got) != 1 || got[0] != `tags › 1: "b" → "x"` {
		t.Errorf("index diff = %q", got)
	}
	f = Field{Path: "/tables", Current: json.RawMessage(`[{"id":"a","name":"one"},{"id":"b","name":"two"}]`), Proposed: json.RawMessage(`[{"id":"a","name":"one"}]`)}
	if got := lines(f.Diff(8)); len(got) != 1 || got[0] != `tables › two: removed` {
		t.Errorf("removed item = %q", got)
	}
	f = Field{Path: "/tags", Current: json.RawMessage(`["a"]`), Proposed: json.RawMessage(`["a","b"]`)}
	if got := lines(f.Diff(8)); len(got) != 1 || got[0] != `tags: ["a"] → ["a","b"]` {
		t.Errorf("unkeyed length change = %q", got)
	}
}

// Many changed leaves are capped with "and N more"; long values are cut one
// by one.
func TestDiffIsCappedAndValuesAreTruncated(t *testing.T) {
	var before, after []string
	for i := range 12 {
		before = append(before, fmt.Sprintf(`{"id":"c%d","name":"col%d","type":"text"}`, i, i))
		after = append(after, fmt.Sprintf(`{"id":"c%d","name":"col%d","type":"integer"}`, i, i))
	}
	f := Field{Path: "/columns", Current: json.RawMessage("[" + strings.Join(before, ",") + "]"), Proposed: json.RawMessage("[" + strings.Join(after, ",") + "]")}
	got := f.Diff(5)
	if len(got) != 6 || got[5].Change != "and 7 more" || got[0].Name != "columns › col0 › type" {
		t.Errorf("capped diff = %q", lines(got))
	}
	long := strings.Repeat("x", 300)
	f = Field{Path: "/source", Current: json.RawMessage(`"` + long + `"`), Proposed: json.RawMessage(`"short"`)}
	d := f.Diff(5)
	if len(d) != 1 || !strings.HasSuffix(d[0].Change, `→ "short"`) || len(d[0].Change) > 100 {
		t.Errorf("long value = %q", d[0].Change)
	}
}

// Issue #116 (d): after Accept the headline says the proposal was accepted
// and applied; after Dismiss, that it was dismissed.
func TestHeadlineAfterAcceptAndDismiss(t *testing.T) {
	var r Run
	r.Begin("fail fast")
	r.Response(200, `{"outcome":{"runId":"r1","text":"Waiting as a proposal.","stop":"done","applied":[],
		"proposals":[{"id":"p1","summary":"s","fields":[]},{"id":"p2","summary":"s","fields":[]}],"errors":[]}}`)
	r.Resolved("p1", "accepted")
	r.Resolved("p1", "accepted") // the event after the answer: counted once
	if h := r.Headline(); h != "1 proposal accepted, 1 proposal to review." {
		t.Errorf("after accept: %q", h)
	}
	ev(t, &r, map[string]any{"type": "proposal_resolved", "id": "p2", "resolution": "dismissed"})
	if h := r.Headline(); h != "1 proposal accepted, 1 proposal dismissed." {
		t.Errorf("after dismiss: %q", h)
	}
	ev(t, &r, map[string]any{"type": "proposal_resolved", "id": "p2", "resolution": "dismissed"}) // a duplicate echo
	if r.Accepted != 1 || r.Dismissed != 1 {
		t.Errorf("accepted = %d", r.Accepted)
	}
}

// Issue #116 (e): refused calls are counted in the headline.
func TestHeadlineCountsRefusedCalls(t *testing.T) {
	var r Run
	r.Begin("x")
	r.Response(200, `{"outcome":{"runId":"r1","stop":"done","applied":[{"changeId":"c1"},{"changeId":"c2"}],"proposals":[],
		"errors":["add block \"accounts\": duplicate","connect \"a\" to \"b\": no port"]}}`)
	if h := r.Headline(); h != "2 changes applied, 2 changes refused." {
		t.Errorf("headline = %q", h)
	}
}

// Issue #116 (a): a run stopped by its turn or time limit says what happened
// and what to do.
func TestHeadlineAfterTheTurnLimitSaysToContinue(t *testing.T) {
	var r Run
	r.Begin("x")
	r.Response(200, `{"outcome":{"runId":"r1","stop":"max_turns","applied":[{"changeId":"c1"},{"changeId":"c2"}],"proposals":[],"errors":[]}}`)
	want := `2 changes applied. The model ran out of turns before it finished; the applied changes are listed below. Send "continue" to let it finish.`
	if h := r.Headline(); h != want {
		t.Errorf("headline = %q", h)
	}
	r.Response(200, `{"outcome":{"runId":"r1","stop":"time_limit","applied":[],"proposals":[],"errors":[]}}`)
	if h := r.Headline(); !strings.Contains(h, "ran out of time") || !strings.Contains(h, `"continue"`) {
		t.Errorf("headline = %q", h)
	}
}

func spansText(sp []Span) string {
	var b strings.Builder
	for _, s := range sp {
		switch {
		case s.Bold:
			b.WriteString("<b>" + s.Text + "</b>")
		case s.Code:
			b.WriteString("<code>" + s.Text + "</code>")
		default:
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

func blocksText(bs []Block) string {
	var out []string
	for _, b := range bs {
		var ls []string
		for _, l := range b.Lines {
			ls = append(ls, spansText(l))
		}
		out = append(out, b.Kind+"["+strings.Join(ls, "|")+"]")
	}
	return strings.Join(out, " ")
}

// Issue #116 (f): the model's text is split into bold, inline code, lines
// and lists, so the UI renders them as elements with text content only.
func TestRichTextSplitsBoldCodeLinesAndLists(t *testing.T) {
	for in, want := range map[string]string{
		"Added **night2-store** with `orders`.":  "p[Added <b>night2-store</b> with <code>orders</code>.]",
		"one\ntwo":                               "p[one|two]",
		"Done:\n- a **b**\n- `c`\n\nAfter.":      "p[Done:] ul[a <b>b</b>|<code>c</code>] p[After.]",
		"1. first\n2. second":                    "ol[first|second]",
		"## Plan\nText":                          "p[<b>Plan</b>|Text]",
		"unclosed **bold and `code":              "p[unclosed **bold and `code]",
		"<script>alert(1)</script> **<b>x</b>**": "p[<script>alert(1)</script> <b><b>x</b></b>]",
		"__also bold__ and * star *":             "p[<b>also bold</b> and * star *]",
		"a `**not bold**` b":                     "p[a <code>**not bold**</code> b]",
		"":                                       "",
		"  \n":                                   "",
	} {
		if got := blocksText(Rich(in)); got != want {
			t.Errorf("Rich(%q) = %q, want %q", in, got, want)
		}
	}
	if got := spansText(Inline("Why: **because** `x`\nnext")); got != "Why: <b>because</b> <code>x</code> next" {
		t.Errorf("Inline = %q", got)
	}
}
