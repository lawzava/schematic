package main

import "testing"

func TestSessionGate(t *testing.T) {
	for _, tc := range []struct {
		status int
		header string
		want   sessionState
	}{
		{204, "", signedIn},
		{401, "", signedOut},
		{200, "signed-out", signedOut},
		{200, "", sessionUnknown},
		{0, "", sessionUnknown},
		{503, "", sessionUnknown},
	} {
		if got := sessionResult(tc.status, tc.header); got != tc.want {
			t.Errorf("%d %q: session = %v, want %v", tc.status, tc.header, got, tc.want)
		}
	}
}

func TestInviteFragment(t *testing.T) {
	for _, tc := range []struct {
		hash, code string
		scrub      bool
	}{
		{"", "", false},
		{"#starter", "", false},
		{"#invite=abc%2D123", "abc-123", true},
		{"#invite=", "", true},
		{"#invite=%zz", "", true},
		{"#invite=first&invite=second", "", true},
	} {
		if code, scrub := inviteFragment(tc.hash); code != tc.code || scrub != tc.scrub {
			t.Errorf("%q: got %q, scrub %v", tc.hash, code, scrub)
		}
	}
}

func TestBeginFailure(t *testing.T) {
	if beginFailure(200, true) != "" || beginFailure(200, false) != "" {
		t.Fatal("successful ceremony blocked")
	}
	const invalid = "This invite is invalid or expired. Check the code or ask for a new invite."
	if beginFailure(401, true) != invalid || beginFailure(401, false) == invalid || beginFailure(429, true) == invalid {
		t.Fatal("only rejected invites should suggest replacing the code")
	}
}
