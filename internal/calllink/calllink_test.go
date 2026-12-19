package calllink

import (
	"slices"
	"testing"
)

// TestM6CallLinkRule pins the rule runtime/logic and kinds share.
func TestM6CallLinkRule(t *testing.T) {
	links := []Link{{"data-api", "id-shop", "shop"}, {"outbound", "id-mail", "mail"}, {"call", "id-other", "other"}}
	for _, tc := range []struct {
		port, target string
		want         []int
	}{
		{"", "shop", []int{0}},
		{"", "id-shop", []int{0}},
		{"data-api", "shop", []int{0}},
		{"outbound", "shop", nil},
		{"", "nope", nil},
		{"data-api", "", []int{0}},
		{"", "", []int{0, 1, 2}},
		{"objects", "", nil},
	} {
		if got := Match(links, tc.port, tc.target); !slices.Equal(got, tc.want) {
			t.Errorf("Match(%q, %q) = %v, want %v", tc.port, tc.target, got, tc.want)
		}
	}
	if got := Match(links[:1], "", ""); !slices.Equal(got, []int{0}) {
		t.Errorf("a single edge is the implicit target: %v", got)
	}
}

// TestM6CallLinkByTargetID pins that a target ID decides alone: a stale
// target slug, even one that names another linked block, does not count.
func TestM6CallLinkByTargetID(t *testing.T) {
	links := []Link{{"data-api", "id-shop", "shop"}, {"data-api", "id-old", "old"}}
	for _, tc := range []struct {
		port, id, target string
		want             []int
	}{
		{"", "id-shop", "old", []int{0}},
		{"", "id-shop", "", []int{0}},
		{"outbound", "id-shop", "shop", nil},
		{"", "id-gone", "shop", nil},
		{"", "", "old", []int{1}},
	} {
		if got := Resolve(links, tc.port, tc.id, tc.target); !slices.Equal(got, tc.want) {
			t.Errorf("Resolve(%q, %q, %q) = %v, want %v", tc.port, tc.id, tc.target, got, tc.want)
		}
	}
}

// TestM6CallActions pins the actions runtime/logic, runtime/integration and
// kinds share (issue #126 item 3).
func TestM6CallActions(t *testing.T) {
	if !slices.Equal(DataActions, []string{"list", "get", "create", "update", "delete", "count"}) {
		t.Fatalf("data actions = %v", DataActions)
	}
	for preset, want := range map[string]string{"email": "send", "http-api": "request", "fax": ""} {
		if got := PresetAction(preset); got != want {
			t.Errorf("PresetAction(%q) = %q, want %q", preset, got, want)
		}
	}
}
