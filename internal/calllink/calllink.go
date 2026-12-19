// Package calllink is the one rule that matches a logic step's call to the
// edges of its logic block (M6: edges are permissions). runtime/logic applies
// it when a step runs; kinds applies it when the step is saved, so both agree
// on what a call reaches, also when it names no target.
package calllink

// Link is an edge a logic block may call through: the block's port, and the
// target block's ID and slug.
type Link struct{ Port, Target, Slug string }

// Match returns the indices of the links that a call through port (any port
// when "") to target (any target when "", else an ID or a slug) matches. One
// match is the link the call uses. None means the block has no edge for it;
// several mean the call must name its target.
func Match(links []Link, port, target string) []int {
	var out []int
	for i, l := range links {
		if (port == "" || l.Port == port) && (target == "" || l.Target == target || l.Slug == target) {
			out = append(out, i)
		}
	}
	return out
}

// Resolve is Match for a step that may also name its target by node ID
// (step.call's targetId, which follows a rename of the block). When targetID
// is set it alone decides; target is then only a label. Callers pass a
// targetID only while it names a block of the graph (kinds drops one that
// does not, and the call falls back to target).
func Resolve(links []Link, port, targetID, target string) []int {
	if targetID == "" {
		return Match(links, port, target)
	}
	var out []int
	for i, l := range links {
		if (port == "" || l.Port == port) && l.Target == targetID {
			out = append(out, i)
		}
	}
	return out
}

// DataActions are the actions of a call to a data block, as runtime/logic
// runs them through the Data API.
var DataActions = []string{"list", "get", "create", "update", "delete", "count"}

// presetActions is the one action each integration preset supports.
var presetActions = map[string]string{"email": "send", "http-api": "request"}

// PresetAction is the action an integration preset supports (send for
// email, request for http-api), or "" for a preset this build does not have.
// runtime/integration runs a call by it; kinds refuses another action when
// the step is saved.
func PresetAction(preset string) string { return presetActions[preset] }
