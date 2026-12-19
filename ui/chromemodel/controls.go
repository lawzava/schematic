package chromemodel

import "strings"

// ControlIDs is the fixed chrome control list used by the rectangle export.
// Palette choices and timeline entries are added by their container selectors.
func ControlIDs() []string {
	ids := []string{"sc-plan-chip", "sc-prod-chip", "sc-promote", "sc-timeline-toggle", "sc-captures-toggle", "sc-env-toggle", "sc-clean-toggle", "sc-feedback"}
	for _, mode := range ToolNames {
		ids = append(ids, "sc-tool-"+mode)
	}
	ids = append(ids, "sc-timeline-close", "sc-timeline-refresh", "sc-timeline-more",
		"sc-captures-close", "sc-captures-tab-all", "sc-captures-tab-email", "sc-captures-tab-request", "sc-captures-refresh", "sc-captures-more", "sc-captures-back",
		"sc-envvals-close", "sc-envvals-env", "sc-envvals-name", "sc-envvals-kind", "sc-envvals-value", "sc-envvals-save")
	return append(ids, "sc-account-toggle", "sc-account-close", "sc-passkey-add", "sc-sign-out", "sc-prompt-input", "sc-prompt-send", "sc-proposals-chip", "sc-upgrade-review",
		"sc-more-toggle", "sc-agents-toggle", "sc-agents-close", "sc-apps-toggle", "sc-apps-close", "sc-welcome-close", "sc-starters-reopen", "sc-starter", "sc-question", "sc-create-poll",
		"sc-invitations-toggle", "sc-welcome-invitations", "sc-invitations-close", "sc-invitations-refresh", "sc-link-create", "sc-link-copy", "sc-link-done")
}

// ShortVersion is the build label's text: the revision cut to 12
// characters, keeping a suffix such as "-dirty".
func ShortVersion(v string) string {
	head, rest, cut := strings.Cut(v, "-")
	if len(head) <= 12 {
		return v
	}
	if cut {
		rest = "-" + rest
	}
	return head[:12] + rest
}

func ControlSelector() string {
	ids := ControlIDs()
	for i := range ids {
		ids[i] = "#" + ids[i]
	}
	return strings.Join(ids, ", ") + ", #sc-palette button, #sc-palette select, #sc-palette textarea, #sc-timeline button, #sc-captures button, #sc-envvals button, #sc-plan-panel button, #sc-prompt-result button, .sc-overlay.open button, .sc-overlay.open textarea, .sc-overlay.open input, .sc-overlay.open select"
}
