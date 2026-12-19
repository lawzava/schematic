package promptmodel

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// F6: two long strings that differ late show the part where they differ.
func TestDiffShowsTheWindowAroundTheFirstDifference(t *testing.T) {
	head, tail := strings.Repeat("a", 200), strings.Repeat("z", 100)
	f := Field{Path: "/source", Current: json.RawMessage(`"` + head + "OLD" + tail + `"`), Proposed: json.RawMessage(`"` + head + "NEW" + tail + `"`)}
	d := f.Diff(5)
	if len(d) != 1 {
		t.Fatalf("diff = %+v", d)
	}
	before, after, ok := strings.Cut(d[0].Change, " → ")
	if !ok || before == after {
		t.Fatalf("both sides look the same: %q", d[0].Change)
	}
	for _, side := range []string{before, after} {
		if !strings.HasPrefix(side, "…") || utf8.RuneCountInString(side) > maxValue {
			t.Errorf("side %q (%d runes)", side, utf8.RuneCountInString(side))
		}
	}
	if !strings.Contains(before, "OLD") || !strings.Contains(after, "NEW") {
		t.Errorf("the difference is not in view: %q", d[0].Change)
	}
	// Short values are shown whole.
	f = Field{Path: "/n", Current: json.RawMessage(`"abc"`), Proposed: json.RawMessage(`"abd"`)}
	if got := f.Diff(5)[0].Change; got != `"abc" → "abd"` {
		t.Errorf("short = %q", got)
	}
}

// A stale proposal names the leaves that changed since, not two truncated
// copies of the array (seen in the real-UI recheck of F6).
func TestStaleProposalMessageNamesTheChangedLeaf(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"code": "stale_proposal", "error": "A field this proposal changes was edited after it was made.",
		"fields": []any{map[string]any{"block": "store", "path": "/tables", "current": json.RawMessage(tablesNow), "proposed": json.RawMessage(tablesProposed)}}})
	remove, msg := ResolveResult(409, string(body))
	if remove || !strings.Contains(msg, `store: tables › customers › columns › name › name is now "name" (proposed "full_name")`) {
		t.Errorf("msg = %q", msg)
	}
}

// F7: a tab that only follows the events shows the refused calls and the
// same headline as the tab that sent the prompt.
func TestObserverGetsRefusedCallsFromTheDoneEvent(t *testing.T) {
	var r Run
	ev(t, &r, map[string]any{"runId": "r1", "type": "start", "prompt": "demo: refused calls"})
	for _, id := range []string{"c1", "c2"} {
		ev(t, &r, map[string]any{"runId": "r1", "type": "applied", "applied": map[string]any{"changeId": id, "summary": "s"}})
	}
	ev(t, &r, map[string]any{"runId": "r1", "type": "tool_error", "text": "add block \"accounts\": duplicate"})
	ev(t, &r, map[string]any{"runId": "r1", "type": "done", "stop": "done", "errors": []string{`add block "accounts": duplicate`, `connect "a" to "b": no port`}})
	if r.Mine || len(r.Errors) != 2 || r.Headline() != "2 changes applied, 2 changes refused." {
		t.Errorf("observer: errors %q headline %q", r.Errors, r.Headline())
	}
}

// F8: after a reload no run is shown; accepting a listed proposal still says
// what happened, once, and keeps the panel up.
func TestResolutionFeedbackAfterReload(t *testing.T) {
	var r Run
	if r.IdleHeadline(2) != "Proposals waiting for you" || !r.HasNews(2) || r.HasNews(0) {
		t.Fatalf("idle: %q", r.IdleHeadline(2))
	}
	r.Resolved("p1", "accepted")
	ev(t, &r, map[string]any{"type": "proposal_resolved", "id": "p1", "resolution": "accepted"}) // the echo
	if got := r.IdleHeadline(1); got != "1 proposal accepted, 1 proposal to review." {
		t.Errorf("one left: %q", got)
	}
	r.Resolved("p2", "dismissed")
	if got := r.IdleHeadline(0); got != "1 proposal accepted, 1 proposal dismissed." || !r.HasNews(0) {
		t.Errorf("none left: %q", got)
	}
}

// F8: an older proposal resolved while another prompt runs or after it is
// counted in that run's headline; a duplicate event across the new start is
// not counted twice.
func TestResolutionFeedbackAfterAnotherPromptStarted(t *testing.T) {
	var r Run
	r.Resolved("p0", "dismissed")
	r.Begin("sign in")
	ev(t, &r, map[string]any{"runId": "r2", "type": "start"})
	ev(t, &r, map[string]any{"type": "proposal_resolved", "id": "p0", "resolution": "dismissed"}) // late echo
	ev(t, &r, map[string]any{"type": "proposal_resolved", "id": "p9", "resolution": "accepted"})  // an older run's
	r.Response(200, `{"outcome":{"runId":"r2","text":"Added users.","stop":"done","applied":[{"changeId":"c1"}],"proposals":[],"errors":[]}}`)
	if got := r.Headline(); got != "1 change applied, 1 proposal accepted." {
		t.Errorf("headline = %q", got)
	}
	if r.ReplyLabel() != "" {
		t.Errorf("the run's own text is current: label %q", r.ReplyLabel())
	}
}

// F11: the set of counted resolutions keeps only the most recent IDs, and
// still stops a duplicate of a recent one.
func TestResolvedSetIsBounded(t *testing.T) {
	var r Run
	for i := range maxResolvedIDs + 100 {
		r.Resolved(fmt.Sprint("p", i), "dismissed")
	}
	if len(r.resolved) > maxResolvedIDs || len(r.resolvedOrder) > maxResolvedIDs {
		t.Errorf("resolved holds %d IDs (order %d), want at most %d", len(r.resolved), len(r.resolvedOrder), maxResolvedIDs)
	}
	before := r.Dismissed
	r.Resolved(fmt.Sprint("p", maxResolvedIDs+99), "dismissed")
	if r.Dismissed != before {
		t.Error("a recent duplicate was counted again")
	}
}

// J1: once a run's own proposal is resolved, its text is labelled as the
// model's note at the time, not the current state.
func TestReplyIsLabelledAfterItsProposalIsResolved(t *testing.T) {
	var r Run
	r.Begin("fail fast")
	r.Response(200, `{"outcome":{"runId":"r1","text":"The change is waiting as a proposal.","stop":"done","applied":[],"proposals":[{"id":"p1","summary":"s","fields":[]}],"errors":[]}}`)
	if r.ReplyLabel() != "" {
		t.Errorf("pending: label %q", r.ReplyLabel())
	}
	r.Resolved("p1", "accepted")
	if r.ReplyLabel() != "The model's note when it finished:" {
		t.Errorf("label = %q", r.ReplyLabel())
	}
}
