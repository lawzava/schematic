package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInvitationDashboardWire(t *testing.T) {
	var d invitationDashboard
	err := json.Unmarshal([]byte(`{"capacity":{"available":2,"total":4},"links":[{"id":"a","label":"Team","uses":2,"maxUses":5,"expiresAt":"2026-03-04T18:00:00Z"}],"members":[{"linkId":"a","name":"Member","state":"suspended","dailyCalls":0,"maxDailyCalls":12}]}`), &d)
	if err != nil || d.Capacity.Available != 2 || d.Capacity.Total != 4 || len(d.Links) != 1 || len(d.Members) != 1 {
		t.Fatalf("dashboard: %+v, %v", d, err)
	}
	l, m := d.Links[0], d.Members[0]
	if l.ID != m.LinkID || l.Label != "Team" || l.ExpiresAt.Day() != 4 || m.Name != "Member" || m.State != "suspended" || m.MaxDailyCalls != 12 || m.DailyCalls != 0 {
		t.Fatalf("link/member: %+v %+v", l, m)
	}
}

func TestJoinFragment(t *testing.T) {
	token := strings.Repeat("A", 26)
	for _, tc := range []struct {
		hash, want string
		scrub      bool
	}{
		{"#join=" + token, token, true},
		{"#invite=" + token, "", false},
		{"#join=", "", true},
		{"#join=%xx", "", true},
		{"#join=" + token + "&join=" + token, "", true},
		{"#invite=a&join=" + token, "", true},
		{"#join=" + token + "/", "", true},
		{"#join=short", "", true},
		{"#starter", "", false},
	} {
		if got, scrub := joinFragment(tc.hash); got != tc.want || scrub != tc.scrub {
			t.Errorf("%s: got %q, scrub %v", tc.hash, got, scrub)
		}
	}
}

func TestGuestDestination(t *testing.T) {
	const home = "https://operator.test"
	for _, origin := range []string{"https://guest.test", "https://guest.test:4443"} {
		if !guestDestination(origin, home) {
			t.Error("rejected", origin)
		}
	}
	for _, origin := range []string{"", home, "https://OPERATOR.test:443", "http://guest.test", "https://guest.test/", "https://guest.test?x", "https://guest.test#x", "https://name@guest.test", "https://guest.test\\@other.test"} {
		if guestDestination(origin, home) {
			t.Error("accepted", origin)
		}
	}
}

func TestLinkSummary(t *testing.T) {
	l := invitationLink{Uses: 2, MaxUses: 3}
	if l.state() != "Active" || l.usage() != "2 of 3 used" {
		t.Fatal(l)
	}
	l.Uses = 3
	if l.state() != "Full" {
		t.Fatal(l)
	}
	l.MaxUses = 0
	if l.state() != "Active" || l.usage() != "3 used · all available" {
		t.Fatal(l)
	}
	l.Expired = true
	if l.state() != "Expired" {
		t.Fatal(l)
	}
	l.Revoked = true
	if l.state() != "Revoked" {
		t.Fatal(l)
	}
}

func TestJoinFailures(t *testing.T) {
	for code, want := range map[string]string{"full": "full", "capacity": "available", "suspended": "suspended", "retired": "retired", "inactive": "expired", "busy": "try again", "cookie": "cookies", "invalid": "invalid", "unknown": "try again"} {
		if !strings.Contains(joinFailure(code), want) {
			t.Error(code, joinFailure(code))
		}
	}
}
