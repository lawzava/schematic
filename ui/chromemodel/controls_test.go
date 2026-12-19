package chromemodel

import (
	"reflect"
	"testing"
)

func TestM1_11ControlsExportEveryChromeControl(t *testing.T) {
	want := []string{
		"sc-plan-chip", "sc-prod-chip", "sc-promote", "sc-timeline-toggle", "sc-captures-toggle", "sc-env-toggle", "sc-clean-toggle", "sc-feedback",
		"sc-tool-select", "sc-tool-hand", "sc-tool-add", "sc-tool-connect", "sc-tool-pen", "sc-tool-eraser", "sc-tool-note",
		"sc-timeline-close", "sc-timeline-refresh", "sc-timeline-more",
		"sc-captures-close", "sc-captures-tab-all", "sc-captures-tab-email", "sc-captures-tab-request", "sc-captures-refresh", "sc-captures-more", "sc-captures-back",
		"sc-envvals-close", "sc-envvals-env", "sc-envvals-name", "sc-envvals-kind", "sc-envvals-value", "sc-envvals-save",
		"sc-account-toggle", "sc-account-close", "sc-passkey-add", "sc-sign-out", "sc-prompt-input", "sc-prompt-send", "sc-proposals-chip", "sc-upgrade-review",
		"sc-more-toggle", "sc-agents-toggle", "sc-agents-close", "sc-apps-toggle", "sc-apps-close", "sc-welcome-close", "sc-starters-reopen", "sc-starter", "sc-question", "sc-create-poll",
		"sc-invitations-toggle", "sc-welcome-invitations", "sc-invitations-close", "sc-invitations-refresh", "sc-link-create", "sc-link-copy", "sc-link-done",
	}
	if got := ControlIDs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("chrome controls=%v want=%v", got, want)
	}
}

func TestM1_11PhoneToolbarLabelsFitSevenTargets(t *testing.T) {
	want := []string{"Select", "Hand", "Add", "Link", "Pen", "Erase", "Note"}
	for i, mode := range ToolNames {
		if got := ToolLabel(mode); got != want[i] {
			t.Fatalf("%s label=%q want=%q", mode, got, want[i])
		}
	}
	l := LayoutFor(390, 844)
	// Seven 44px targets, six 2px gaps and 8px padding fit without scrolling.
	if l.ToolSize < 44 || 7*l.ToolSize+6*2+8 > 390 {
		t.Fatal("phone targets do not fit")
	}
}

// Issue #117: the build label shows a revision as 12 characters everywhere
// (a local build already does, a release build gives all 40); a "-dirty"
// mark stays. The title keeps the whole value.
func TestShortVersion(t *testing.T) {
	for in, want := range map[string]string{
		"a9a3399f00d1":       "a9a3399f00d1",
		"a9a3399f00d1-dirty": "a9a3399f00d1-dirty",
		"a9a3399f00d1a9a3399f00d1a9a3399f00d1beef": "a9a3399f00d1",
		"dev-a9a3399-dirty":                        "dev-a9a3399-dirty",
		"dev":                                      "dev",
		"":                                         "",
	} {
		if got := ShortVersion(in); got != want {
			t.Errorf("ShortVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
