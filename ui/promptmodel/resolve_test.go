package promptmodel

import (
	"strings"
	"testing"
)

// Accept and dismiss answers: what to do with the proposal on screen.
func TestResolveResult(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		remove bool
		want   string // substring of the message, "" for none
	}{
		"accepted":  {200, `{"changeId":"c"}`, true, ""},
		"gone":      {404, `{"code":"not_found"}`, true, ""},
		"resolved":  {409, `{"code":"proposal_resolved","error":"That proposal was already accepted or dismissed."}`, true, ""},
		"transport": {0, "", false, "Cannot reach"},
		"other":     {500, `{"error":"internal error"}`, false, "internal error"},
		"stale": {409, `{"code":"stale_proposal","error":"A field this proposal changes was edited after it was made.","fields":[{"block":"report","path":"/retries","current":7,"proposed":1}]}`,
			false, "report: retries is now 7 (proposed 1)"},
	} {
		remove, msg := ResolveResult(tc.status, tc.body)
		if remove != tc.remove || (tc.want == "") != (msg == "") || !strings.Contains(msg, tc.want) {
			t.Errorf("%s: remove=%v msg=%q, want remove=%v msg containing %q", name, remove, msg, tc.remove, tc.want)
		}
	}
}

func TestPlaceholderFitsNarrowScreens(t *testing.T) {
	if got := Placeholder(390); got != "Describe a change" {
		t.Errorf("phone placeholder = %q", got)
	}
	// Even with the proposals chip beside it the input is about 400 px wide
	// on a 1440 px screen: about 45 characters of 16 px type.
	if got := Placeholder(1440); !strings.Contains(got, "customers") || len(got) > 45 {
		t.Errorf("wide placeholder = %q (%d chars)", got, len(got))
	}
}
