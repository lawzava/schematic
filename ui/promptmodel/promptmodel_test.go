package promptmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPromptBar(t *testing.T) {
	for _, tc := range []struct {
		body             string
		waiting          int
		visible, compose bool
	}{
		{`{"configured":true,"remaining":0}`, 0, true, true},
		{`{"configured":false}`, 0, false, false},
		{`{"configured":false}`, 1, true, false},
		{`{}`, 0, false, false},
		{`{"configured":"true"}`, 1, true, false},
	} {
		enabled := Configured(tc.body)
		if enabled != tc.compose || ShowBar(enabled, tc.waiting) != tc.visible {
			t.Errorf("unexpected prompt state for %+v", tc)
		}
	}
}

func TestServerManagedPrompts(t *testing.T) {
	var r Run
	r.Response(409, `{"code":"llm_not_configured","error":"obsolete setup instructions"}`)
	if r.Status != Failed || r.Headline() != "Prompts are unavailable. Contact your workspace operator." {
		t.Errorf("configuration failure: %+v", r)
	}
}

func ev(t *testing.T, r *Run, v map[string]any) string {
	t.Helper()
	b, _ := json.Marshal(v)
	resolved, err := r.Event(b)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestRunFollowsTheEventsOfAPrompt(t *testing.T) {
	var r Run
	r.Begin("customers, orders, nightly report")
	if r.Status != Running || !r.Mine || r.Headline() != "Thinking…" {
		t.Fatalf("after Begin: %+v %q", r, r.Headline())
	}
	ev(t, &r, map[string]any{"runId": "r1", "type": "start", "prompt": "customers, orders, nightly report"})
	ev(t, &r, map[string]any{"runId": "r1", "type": "turn", "turn": 1})
	ev(t, &r, map[string]any{"runId": "r1", "type": "text", "text": "Adding "})
	ev(t, &r, map[string]any{"runId": "r1", "type": "text", "text": "storage."})
	ev(t, &r, map[string]any{"runId": "r1", "type": "tool", "text": "add_block"})
	if r.Text != "Adding storage." || r.Headline() != "Working: add block" {
		t.Errorf("mid run: text %q headline %q", r.Text, r.Headline())
	}
	a := map[string]any{"changeId": "c1", "tool": "add_block", "summary": `Add data block "data"`, "rationale": "Customers need tables."}
	ev(t, &r, map[string]any{"runId": "r1", "type": "applied", "applied": a})
	ev(t, &r, map[string]any{"runId": "r1", "type": "applied", "applied": a}) // a replay
	if len(r.Applied) != 1 || r.Applied[0].Rationale != "Customers need tables." {
		t.Errorf("applied = %+v", r.Applied)
	}
	ev(t, &r, map[string]any{"runId": "r1", "type": "tool_error", "text": "add_block: tables must be an array"})
	if len(r.Retries) != 1 {
		t.Errorf("retries = %v", r.Retries)
	}
	ev(t, &r, map[string]any{"runId": "r1", "type": "done", "stop": "done"})
	if r.Status != Done || r.Headline() != "1 change applied." {
		t.Errorf("done: %q", r.Headline())
	}
}

func TestAnotherTabsRunReplacesWhatIsShown(t *testing.T) {
	var r Run
	ev(t, &r, map[string]any{"runId": "x1", "type": "start", "prompt": "sign in"})
	if r.Mine || r.Prompt != "sign in" || r.Status != Running {
		t.Fatalf("run = %+v", r)
	}
	ev(t, &r, map[string]any{"runId": "x1", "type": "applied", "applied": map[string]any{"changeId": "c9", "summary": "Add users block"}})
	// A late event of an older run is ignored.
	ev(t, &r, map[string]any{"runId": "old", "type": "applied", "applied": map[string]any{"changeId": "c0"}})
	if len(r.Applied) != 1 {
		t.Errorf("applied = %+v", r.Applied)
	}
	// A new start replaces the run.
	ev(t, &r, map[string]any{"runId": "x2", "type": "start", "prompt": "fail fast"})
	if r.ID != "x2" || len(r.Applied) != 0 {
		t.Errorf("run = %+v", r)
	}
}

func TestProposalEventsAndResolution(t *testing.T) {
	var r Run
	r.Begin("fail fast")
	ev(t, &r, map[string]any{"runId": "r1", "type": "start"})
	p := map[string]any{"id": "p1", "summary": `Configure "report": retries`, "rationale": "Fail fast.",
		"fields": []any{map[string]any{"ownerId": "n1", "block": "report", "path": "/retries", "source": "user", "current": 3, "proposed": 1}}}
	ev(t, &r, map[string]any{"runId": "r1", "type": "proposal", "proposal": p})
	ev(t, &r, map[string]any{"runId": "r1", "type": "proposal", "proposal": p})
	ev(t, &r, map[string]any{"runId": "r1", "type": "done", "stop": "done"})
	if len(r.Proposals) != 1 || r.Headline() != "1 proposal to review." {
		t.Fatalf("proposals = %+v, headline %q", r.Proposals, r.Headline())
	}
	if got := r.Proposals[0].Fields[0].FieldName(); got != "report: retries" {
		t.Errorf("field name = %q", got)
	}
	if got := r.Proposals[0].Fields[0].Change(); got != "3 → 1" {
		t.Errorf("change = %q", got)
	}
	var list Proposals
	list.Add(r.Proposals[0])
	list.Add(r.Proposals[0])
	if len(list.List) != 1 {
		t.Fatalf("list = %+v", list.List)
	}
	if id := ev(t, &r, map[string]any{"type": "proposal_resolved", "id": "p1", "resolution": "accepted"}); id != "p1" {
		t.Errorf("resolved id = %q", id)
	}
	r.DropProposal("p1")
	if len(r.Proposals) != 0 || r.Headline() != "1 proposal accepted." {
		t.Errorf("after resolving: %+v %q", r.Proposals, r.Headline())
	}
	if !list.Remove("p1") || list.Remove("p1") {
		t.Error("Remove should drop once")
	}
}

func TestResponseSuccessAndErrors(t *testing.T) {
	var r Run
	r.Begin("x")
	r.Response(200, `{"outcome":{"runId":"r1","text":"Done.","stop":"done","applied":[{"changeId":"c1","summary":"s","rationale":"why"}],"proposals":[{"id":"p1","summary":"s","fields":[]}],"errors":[]}}`)
	if r.Status != Done || len(r.Applied) != 1 || len(r.Proposals) != 1 || r.Text != "Done." || r.Headline() != "1 change applied, 1 proposal to review." {
		t.Errorf("success: %+v %q", r, r.Headline())
	}

	r.Begin("x")
	r.Response(429, `{"code":"usage_limit","error":"limit","outcome":{"runId":"r2","applied":[{"changeId":"c1"}],"proposals":[],"errors":[]}}`)
	if r.Status != Paused || len(r.Applied) != 1 || !strings.HasPrefix(r.Headline(), "Paused: workspace prompt limit") {
		t.Errorf("usage limit: %+v", r)
	}

	r.Begin("x")
	r.Response(422, `{"code":"secret_in_prompt","error":"The prompt contains a stored key or token, so it was not sent."}`)
	if r.Status != Failed || r.Headline() != "The prompt contains a stored key or token, so it was not sent." {
		t.Errorf("secret: %+v", r)
	}

	r.Begin("x")
	r.Response(0, "")
	if r.Status != Failed || !strings.Contains(r.Headline(), "Cannot reach") {
		t.Errorf("transport: %+v", r)
	}

	r.Begin("x")
	r.Response(502, "<html>bad gateway</html>")
	if r.Status != Failed || !strings.Contains(r.Headline(), "Unreadable") {
		t.Errorf("garbage: %+v", r)
	}

	r.Begin("x")
	r.Response(200, `{"outcome":{"runId":"r3","stop":"repair_limit","applied":[],"proposals":[],"errors":["add_block: bad"]}}`)
	if h := r.Headline(); h != `1 change refused. Stopped: some changes were not valid. Send "continue" to let the model try again.` || len(r.Errors) != 1 {
		t.Errorf("repair limit: %q %+v", h, r.Errors)
	}
}

func TestScope(t *testing.T) {
	if Scope(nil) != "Whole project" || Scope([]string{"Data"}) != "Selected: Data" || Scope([]string{"a", "b", "c"}) != "Selected: 3 blocks" {
		t.Error("scope text")
	}
}

func TestErrorMessage(t *testing.T) {
	if ErrorMessage(409, `{"error":"Conflict."}`) != "Conflict." || !strings.Contains(ErrorMessage(0, ""), "Cannot reach") || !strings.Contains(ErrorMessage(500, "boom"), "500") {
		t.Error("error messages")
	}
}

func TestFieldNameForDeepPathsAndRemovals(t *testing.T) {
	f := Field{Block: "data", Path: "/tables/0/name", Current: json.RawMessage(`"a"`), Proposed: json.RawMessage(`null`)}
	if f.FieldName() != "data: tables › 0 › name" || f.Change() != `"a" → removed` {
		t.Errorf("%q %q", f.FieldName(), f.Change())
	}
	if (Field{Path: ""}).FieldName() != "config" {
		t.Error("root path")
	}
	// M3: a pinned column is named by its id.
	if got := (Field{Block: "store", Path: "/tables/~[t-orders]/columns/~[c-first]/name"}).FieldName(); got != "store: tables › t-orders › columns › c-first › name" {
		t.Errorf("id path = %q", got)
	}
	// The server's label names the items by their names.
	if got := (Field{Block: "store", Path: "/tables/~[t-orders]/columns/~[c-first]/name", Label: "tables › orders › columns › first › name"}).FieldName(); got != "store: tables › orders › columns › first › name" {
		t.Errorf("labelled id path = %q", got)
	}
}

// A prompt typed while a run goes on was erased when the run succeeded. Only
// the text that was sent is cleared; anything else stays as a draft.
func TestClearsInputOnlyWhenItStillHoldsTheSentPrompt(t *testing.T) {
	cases := []struct {
		input, sent string
		want        bool
	}{
		{"sign in", "sign in", true},
		{"  sign in \n", "sign in", true}, // submit trims the text it sends
		{"", "sign in", true},             // emptied during the run: no draft either
		{"fail fast", "sign in", false},   // typed during the run
		{"sign in and fail fast", "sign in", false},
	}
	for _, c := range cases {
		if got := ClearsInput(c.input, c.sent); got != c.want {
			t.Errorf("ClearsInput(%q, %q) = %v, want %v", c.input, c.sent, got, c.want)
		}
	}
}
