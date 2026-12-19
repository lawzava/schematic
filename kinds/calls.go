package kinds

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/internal/calllink"
	"github.com/lawzava/schematic/model"
)

// Edges are permissions (M6, issue #115): a step.call reaches only a block its
// logic block has an edge to. The runtime refuses any other call when it runs
// (runtime/logic Block.link, then the Data API's table and mode grant);
// checkCall refuses it when it is written. Go code steps name their targets in
// their source, not in config, so only the runtime checks them.

// stepCall is the part of a step.call config that says what it reaches.
// TargetID and ActionID are the IDs the platform stores next to target and
// action (call_target.go).
type stepCall struct {
	Target   string `json:"target"`
	TargetID string `json:"targetId"`
	Port     string `json:"port"`
	Action   string `json:"action"`
	ActionID string `json:"actionId"`
	Table    string `json:"table"`
}

func stepCallOf(n model.Node) stepCall {
	var c stepCall
	_ = json.Unmarshal(n.Config, &c)
	return c
}

// callPort is how a logic block reaches a kind of block: its port, the
// target's port and the target's kind, as compileLogicGraph links them.
type callPort struct{ from, to, kind string }

var callPorts = []callPort{{"data-api", "data-api", "data"}, {"call", "invoke", "logic"}, {"outbound", "outbound", "integration"}}

func portFor(kind string) (callPort, bool) {
	for _, p := range callPorts {
		if p.kind == kind {
			return p, true
		}
	}
	return callPort{}, false
}

// callLink is one edge a step of the logic block may call through.
type callLink struct {
	edge   model.Edge
	port   callPort
	target model.Node
}

func callLinks(logic string, m ModelView) []callLink {
	var out []callLink
	for _, e := range m.Edges() {
		if e.FromNode != logic {
			continue
		}
		for _, p := range callPorts {
			if e.FromPort != p.from || e.ToPort != p.to {
				continue
			}
			if t, ok := m.Node(e.ToNode); ok && t.Kind == p.kind {
				out = append(out, callLink{e, p, t})
			}
		}
	}
	return out
}

func nodeName(n model.Node) string { return cmp.Or(n.Slug, n.ID) }

// edgeCache answers Edges from one read: ValidateChange checks every
// step.call against the same graph, and a model view may query for each call.
type edgeCache struct {
	ModelView
	edges []model.Edge
}

func cacheEdges(m ModelView) edgeCache  { return edgeCache{m, m.Edges()} }
func (c edgeCache) Edges() []model.Edge { return c.edges }

// callIssue is why a step cannot reach what it names: the config field, what
// is wrong, and what to do about it.
type callIssue struct{ path, reason, fix string }

// callProblem says why step.call n cannot reach what it names in graph m, or
// nil when it can. Every step.call is resolved with the runtime's rule
// (internal/calllink); which fields are empty decides nothing by itself. A
// port the runtime does not support is the runtime's to refuse and is not
// checked. nodes is the graph's node list; it only words the problem and may
// be nil.
func callProblem(n model.Node, m ModelView, nodes []model.Node) *callIssue {
	return callProblemFor(n, stepCallOf(n), m, nodes)
}

func callProblemFor(n model.Node, c stepCall, m ModelView, nodes []model.Node) *callIssue {
	switch c.Port {
	case "", "data-api", "call", "outbound":
	default:
		return nil
	}
	logic, ok := m.Node(n.ParentID)
	if !ok {
		return nil
	}
	c = currentCall(c, m)
	found := matches(logic.ID, c, m)
	step, l := nodeName(n), nodeName(logic)
	switch {
	case len(found) == 0 && targetName(c) == "":
		edge := "edge"
		if c.Port != "" {
			edge = c.Port + " edge"
		}
		return &callIssue{"/target", fmt.Sprintf("Step %q has no target, and logic block %q has no %s to call through.", step, l, edge),
			"Set target to a connected block, or connect one first."}
	case len(found) == 0:
		return missingEdge(step, logic, c, nodes)
	case len(found) > 1 && targetName(c) == "":
		names := make([]string, len(found))
		for i, f := range found {
			names[i] = nodeName(f.target)
		}
		return &callIssue{"/target", fmt.Sprintf("Step %q has no target, and logic block %q has several edges it could call through (%s).", step, l, strings.Join(names, ", ")),
			"Set target to one of them, or set port."}
	case len(found) > 1:
		return nil // the runtime asks to set target
	}
	f := found[0]
	if issue := actionProblem(step, f.target, cmp.Or(c.ActionID, c.Action), nodes); issue != nil {
		return issue
	}
	if f.port.kind == "data" && c.Table != "" {
		return grantProblem(step, l, f, c)
	}
	return nil
}

// actionProblem checks a call's action against the block it reaches (issue
// #126): a data action for a data block, the action of an integration's
// preset (internal/calllink, which runtime/integration runs by), a trigger of
// a called logic block (by ID or slug, or its only trigger when the action
// is empty; runtime/logic Block.trigger). An empty action on a data or
// integration call is a step still being written: the runtime refuses it if
// it runs. nodes is the graph's node list; without it triggers are not
// checked.
func actionProblem(step string, target model.Node, action string, nodes []model.Node) *callIssue {
	name := nodeName(target)
	switch target.Kind {
	case "data":
		if action != "" && !slices.Contains(calllink.DataActions, action) {
			return &callIssue{"/action", fmt.Sprintf("Step %q uses action %q, which a data block does not have.", step, action), "Use list, get, create, update or delete. For an exact total, use count."}
		}
	case "integration":
		var cfg struct{ Preset string }
		_ = json.Unmarshal(target.Config, &cfg)
		preset := cmp.Or(cfg.Preset, "http-api")
		want := calllink.PresetAction(preset)
		if action == "" || want == "" || action == want {
			return nil
		}
		other := ""
		for _, p := range []string{"email", "http-api"} {
			if calllink.PresetAction(p) == action {
				other = p
			}
		}
		fix := "Use " + want + "."
		if other != "" {
			fix = fmt.Sprintf("Use %s, or set the integration's preset to %s.", want, other)
		}
		return &callIssue{"/action", fmt.Sprintf("Step %q uses action %q, but integration %q is an %s integration, which supports %s.", step, action, name, preset, want), fix}
	case "logic":
		if nodes == nil {
			return nil
		}
		triggers := triggersOf(target.ID, nodes)
		names := make([]string, len(triggers))
		for i, t := range triggers {
			names[i] = nodeName(t)
		}
		switch {
		case action != "":
			if _, ok := findTrigger(target.ID, action, nodes); ok {
				return nil
			}
			fix := fmt.Sprintf("Add a trigger to %s first (or in the same change).", name)
			if len(names) > 0 {
				fix = "Set action to " + orList(names) + "."
			}
			return &callIssue{"/action", fmt.Sprintf("Step %q runs trigger %q of logic block %q, which has no trigger %q.", step, action, name, action), fix}
		case len(triggers) == 0:
			return &callIssue{"/action", fmt.Sprintf("Step %q runs logic block %q, which has no trigger.", step, name), fmt.Sprintf("Add a trigger to %s first (or in the same change).", name)}
		case len(triggers) > 1:
			return &callIssue{"/action", fmt.Sprintf("Step %q names no trigger, and logic block %q has several (%s).", step, name, strings.Join(names, ", ")), "Set action to one of them."}
		}
	}
	return nil
}

// triggersOf are the trigger nodes of logic block id, in graph order.
func triggersOf(id string, nodes []model.Node) []model.Node {
	var out []model.Node
	for _, n := range nodes {
		if n.ParentID == id && strings.HasPrefix(n.Kind, "trigger.") {
			out = append(out, n)
		}
	}
	return out
}

// findTrigger finds a trigger of logic block id by ID, else by slug, as
// runtime/logic Block.trigger does.
func findTrigger(id, name string, nodes []model.Node) (model.Node, bool) {
	triggers := triggersOf(id, nodes)
	for _, t := range triggers {
		if t.ID == name {
			return t, true
		}
	}
	for _, t := range triggers {
		if t.Slug == name {
			return t, true
		}
	}
	return model.Node{}, false
}

// orList words choices as "a", "a or b", "a, b or c".
func orList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// matches are the links a call goes through: the rule of runtime/logic's
// Block.link (internal/calllink): the port when set, the target by targetId
// while it names a block, else by target as ID or slug when set, else the
// only candidate.
func matches(logic string, c stepCall, m ModelView) []callLink {
	c = currentCall(c, m)
	links := callLinks(logic, m)
	candidates := make([]calllink.Link, len(links))
	for i, l := range links {
		candidates[i] = calllink.Link{Port: l.port.from, Target: l.target.ID, Slug: l.target.Slug}
	}
	var found []callLink
	for _, i := range calllink.Resolve(candidates, c.Port, c.TargetID, c.Target) {
		found = append(found, links[i])
	}
	return found
}

// missingEdge words a call that matches no edge: it names the edge to add.
func missingEdge(step string, logic model.Node, c stepCall, nodes []model.Node) *callIssue {
	var target *model.Node
	name := targetName(c)
	for i, t := range nodes {
		if t.ParentID == "" && (t.ID == name || t.Slug == name) {
			target = &nodes[i]
			break
		}
	}
	l := nodeName(logic)
	if target == nil {
		return &callIssue{"/target", fmt.Sprintf("Step %q calls %q, which is not a block that logic block %q is connected to.", step, c.Target, l),
			"Set target to the slug of a data, logic or integration block, and connect it first."}
	}
	t := nodeName(*target)
	p, ok := portFor(target.Kind)
	if !ok {
		return &callIssue{"/target", fmt.Sprintf("Step %q calls block %q, a %s block.", step, t, target.Kind), "A step calls data, logic and integration blocks."}
	}
	if c.Port != "" && c.Port != p.from {
		return &callIssue{"/port", fmt.Sprintf("Step %q calls block %q through the %s port, but a %s block is reached through %s.", step, t, c.Port, target.Kind, p.from),
			fmt.Sprintf("Set port to %s, or leave it empty.", p.from)}
	}
	return &callIssue{"/target", fmt.Sprintf("Step %q calls block %q, but logic block %q has no %s edge to it.", step, t, l, p.from),
		fmt.Sprintf("Connect %s's %s port to %s's %s port first (or in the same change).", l, p.from, t, p.to)}
}

// grantProblem checks a data call against its edge the way the Data API does:
// the table must exist, the edge must grant it (no tables list grants all),
// and its mode (read when unset) must allow the action. An action the Data
// API does not know is the runtime's to refuse.
func grantProblem(step, logic string, l callLink, c stepCall) *callIssue {
	var data struct{ Tables []struct{ Name string } }
	_ = json.Unmarshal(l.target.Config, &data)
	exists := false
	for _, t := range data.Tables {
		exists = exists || sqliteName(t.Name) == sqliteName(c.Table)
	}
	target := nodeName(l.target)
	if !exists {
		return &callIssue{"/table", fmt.Sprintf("Step %q uses table %q, which data block %q does not have.", step, c.Table, target), "Use one of its tables."}
	}
	var grant struct {
		Tables []string
		Mode   string
	}
	_ = json.Unmarshal(l.edge.Config, &grant)
	if grant.Tables != nil {
		granted := false
		for _, t := range grant.Tables {
			granted = granted || sqliteName(t) == sqliteName(c.Table)
		}
		if !granted {
			only := "no tables"
			if len(grant.Tables) > 0 {
				only = "only " + strings.Join(grant.Tables, ", ")
			}
			return &callIssue{"/table", fmt.Sprintf("Step %q uses table %q, but the data-api edge from %s to %s grants %s.", step, c.Table, logic, target, only),
				fmt.Sprintf("Add %s to the edge's tables.", c.Table)}
		}
	}
	mode := cmp.Or(grant.Mode, "read")
	switch {
	case (c.Action == "list" || c.Action == "get" || c.Action == "count") && mode == "write":
		return &callIssue{"/action", fmt.Sprintf("Step %q reads table %q (%s), but the data-api edge from %s to %s grants write only.", step, c.Table, c.Action, logic, target),
			"Set the edge's mode to readwrite."}
	case (c.Action == "create" || c.Action == "update" || c.Action == "delete") && mode == "read":
		return &callIssue{"/action", fmt.Sprintf("Step %q writes table %q (%s), but the data-api edge from %s to %s grants read only.", step, c.Table, c.Action, logic, target),
			"Set the edge's mode to readwrite."}
	}
	return nil
}

// checkCall checks a step.call of the final graph of a change against that
// graph. A call the change leaves as it was (same parent, target, port, action
// and table) and that could not reach its target before either is left to
// the runtime, so a model stored before this check keeps loading and its
// other fields stay editable. A call that could reach a block before and
// cannot reach that same block now was broken by this change (an edge
// removed or narrowed, the block removed): that is refused too, and the
// message says so, also when the call sets no target or action (the runtime
// resolves those to the only matching edge and the callee's only trigger).
// A rename of the block that the step names is not a change of permission
// and is not refused here: a step with targetId keeps reaching the block
// (call_target.go); a step stored before targetId then names no block, which
// the runtime reports, until it is written again. A step that the change
// writes and that is unfinished (see unfinished) is accepted: it reaches
// nothing, so there is nothing to protect, and the check applies as soon as
// an edge or a field makes it a call.
func checkCall(n model.Node, nodes, beforeNodes []model.Node, before, after ModelView) []Problem {
	if n.Kind != "step.call" {
		return nil
	}
	issue := callProblem(n, after, nodes)
	if issue == nil {
		return nil
	}
	msg := strings.TrimSpace(issue.reason + " " + issue.fix)
	if b, ok := before.Node(n.ID); ok && b.Kind == n.Kind && b.ParentID == n.ParentID && sameCall(b, n, before, after, beforeNodes, nodes) {
		if callProblem(b, before, beforeNodes) != nil {
			return nil
		}
		// Only a call that names its target (or the trigger it runs) by name
		// alone can be broken by a rename; an implicit target is judged by
		// the edges alone, an empty action by the callee's triggers. The
		// exemption holds only while the step's names reach no other block
		// or trigger after the change than the ones it reached before: a
		// name that now resolves to another node is a new callee.
		c := currentCall(stepCallOf(b), before)
		if was := matches(b.ParentID, c, before); len(was) == 1 {
			if targetName(c) != "" {
				c.Target, c.TargetID = was[0].target.ID, ""
			}
			if t, ok := findTrigger(was[0].target.ID, cmp.Or(c.ActionID, c.Action), beforeNodes); ok && was[0].port.kind == "logic" {
				c.Action, c.ActionID = t.ID, ""
			}
			now := identityOf(n.ParentID, stepCallOf(n), after, nodes)
			same := (now.block == was[0].target.ID || unresolved(now.block)) &&
				(was[0].port.kind != "logic" || now.trigger == c.Action || unresolved(now.trigger))
			if same && c != stepCallOf(n) && callProblemFor(n, c, after, nodes) == nil {
				return nil // the same block and trigger are still reachable: a rename
			}
		}
		logic := n.ParentID
		if p, ok := after.Node(n.ParentID); ok {
			logic = nodeName(p)
		}
		msg = fmt.Sprintf("This change breaks step %q of logic block %q: %s Change or remove the step first, or in the same change.", nodeName(n), logic, issue.reason)
		return []Problem{{NodeID: n.ID, Path: issue.path, Message: msg}}
	}
	if unfinished(n, after) {
		return nil
	}
	return []Problem{{NodeID: n.ID, Path: issue.path, Message: msg}}
}

// sameCall says the change leaves the call of step b as it was in n: the
// call fields are unchanged, or the call reaches the same block and trigger
// (by node ID), port and table before and after the change. Names do not
// count, so a stored step that a write gives its targetId, or whose target
// follows a rename, is the call it was, and a step pointed at another block
// under the same name is not (review F2 of the targetId change).
func sameCall(b, n model.Node, before, after ModelView, beforeNodes, nodes []model.Node) bool {
	if stepCallOf(b) == stepCallOf(n) {
		return true
	}
	return identityOf(b.ParentID, stepCallOf(b), before, beforeNodes) == identityOf(n.ParentID, stepCallOf(n), after, nodes)
}

// unfinished says step.call n sets nothing (no target, port, action or table)
// and its logic block has no edge the runtime could resolve it through, so it
// calls nothing yet. A step with anything set, or with an edge to resolve
// through, is a call (internal/calllink decides, as at run time).
func unfinished(n model.Node, m ModelView) bool {
	c := stepCallOf(n)
	return c == stepCall{} && len(matches(n.ParentID, c, m)) == 0
}
