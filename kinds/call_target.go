package kinds

import (
	"cmp"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/lawzava/schematic/model"
)

// Step targets follow renames. A step.call names the block it calls in
// target, by slug or ID, and the trigger of a called logic block in action.
// A slug is a name a person reads and may change; a rename keeps the node ID.
// So every write of a step.call also stores the ID of the block that target
// names in targetId, and of the trigger that action names in actionId
// (rewriteCallTargets). An ID wins while it names a block (a trigger of it)
// of the graph; one that names nothing is ignored and the name decides
// (currentCall). The M6 check, the compiled step and so the runtime apply
// the same rule.
//
// A rename does not rewrite the steps that call the block: that would write
// other nodes, and their pinned fields, within the rename. The stored name is
// a label that the next write of the step refreshes; the compiled step and
// the read views (CurrentCallTargets) show the current name.

// callPairs are the name and ID fields of one reference, both ways.
var callPairs = map[string]string{"/target": "/targetId", "/targetId": "/target", "/action": "/actionId", "/actionId": "/action"}

// withCallTargets stores targetId and actionId on every write of a step.call.
func withCallTargets(d Definition) Definition {
	d.Rewrite = rewriteCallTargets
	return d
}

// blockByID is the top-level node id of m.
func blockByID(id string, m ModelView) (model.Node, bool) {
	if id == "" {
		return model.Node{}, false
	}
	n, ok := m.Node(id)
	return n, ok && n.ParentID == ""
}

// triggerByID is trigger id of logic block logic in m.
func triggerByID(logic, id string, m ModelView) (model.Node, bool) {
	if logic == "" || id == "" {
		return model.Node{}, false
	}
	n, ok := m.Node(id)
	return n, ok && n.ParentID == logic && strings.HasPrefix(n.Kind, "trigger.")
}

// nodeLister is a view that lists its nodes. The model's views do; kinds
// uses it to find a block or a trigger by slug.
type nodeLister interface{ Nodes() []model.Node }

// currentCall is c as it resolves in m: an ID that names a block (a trigger
// of that block) stays, and the name next to it becomes the current slug
// unless it is that ID; an ID that names nothing is dropped, and the name
// decides as before targetId existed.
func currentCall(c stepCall, m ModelView) stepCall {
	b, ok := blockByID(c.TargetID, m)
	if !ok {
		c.TargetID, c.ActionID = "", ""
		return c
	}
	if c.Target != b.ID {
		c.Target = nodeName(b)
	}
	t, ok := triggerByID(b.ID, c.ActionID, m)
	if !ok {
		c.ActionID = ""
		return c
	}
	if c.Action != t.ID {
		c.Action = nodeName(t)
	}
	return c
}

// stepCallFields reads the call fields of a decoded config.
func stepCallFields(cfg map[string]any) stepCall {
	s := func(k string) string { v, _ := cfg[k].(string); return v }
	return stepCall{Target: s("target"), TargetID: s("targetId"), Port: s("port"), Action: s("action"), ActionID: s("actionId"), Table: s("table")}
}

// setCallFields writes the reference fields of c into cfg; an empty value
// removes its field.
func setCallFields(cfg map[string]any, c stepCall) {
	for k, v := range map[string]string{"target": c.Target, "targetId": c.TargetID, "action": c.Action, "actionId": c.ActionID} {
		if v == "" {
			delete(cfg, k)
		} else {
			cfg[k] = v
		}
	}
}

// currentCallConfig is a step.call config with currentCall applied. A config
// that it leaves as it was is returned byte for byte.
func currentCallConfig(raw json.RawMessage, m ModelView) json.RawMessage {
	var cfg map[string]any
	if decodeJSON(raw, &cfg) != nil || cfg == nil {
		return raw
	}
	c := stepCallFields(cfg)
	now := currentCall(c, m)
	if now == c {
		return raw
	}
	setCallFields(cfg, now)
	out, err := json.Marshal(cfg)
	if err != nil {
		return raw
	}
	return out
}

// nodesView is a ModelView over a list of nodes, without edges.
type nodesView map[string]model.Node

func (v nodesView) Node(id string) (model.Node, bool) { n, ok := v[id]; return n, ok }
func (nodesView) Edges() []model.Edge                 { return nil }

// CurrentCallTargets returns nodes with every step.call showing its current
// target and action: the names of the block and trigger its targetId and
// actionId name now. The prompt context and read_model use it, so a reader
// never sees a name the block had before a rename. nodes is not changed.
func CurrentCallTargets(nodes []model.Node) []model.Node {
	view := make(nodesView, len(nodes))
	for _, n := range nodes {
		view[n.ID] = n
	}
	out := slices.Clone(nodes)
	for i, n := range out {
		if n.Kind == "step.call" {
			out[i].Config = currentCallConfig(n.Config, view)
		}
	}
	return out
}

// resolveBlock finds the block that a step of logic block logic names in
// target when the step is written: the one edge the call matches (the
// runtime's rule, internal/calllink), else a block by ID, else a block by
// slug when the view lists its nodes (a step written before its edge, in
// the same change).
func resolveBlock(logic, port, target string, m ModelView) (model.Node, bool) {
	if target == "" {
		return model.Node{}, false
	}
	if found := matches(logic, stepCall{Port: port, Target: target}, m); len(found) == 1 {
		return found[0].target, true
	}
	if b, ok := blockByID(target, m); ok {
		return b, true
	}
	if l, ok := m.(nodeLister); ok {
		for _, n := range l.Nodes() {
			if n.ParentID == "" && n.Slug == target {
				return n, true
			}
		}
	}
	return model.Node{}, false
}

// resolveTrigger finds the trigger of logic block logic that action names,
// by ID or slug (runtime/logic Block.trigger). An empty action names none:
// the runtime then runs the only trigger, whichever it is at that time.
func resolveTrigger(logic, action string, m ModelView) (model.Node, bool) {
	if action == "" {
		return model.Node{}, false
	}
	if t, ok := triggerByID(logic, action, m); ok {
		return t, true
	}
	if l, ok := m.(nodeLister); ok {
		return findTrigger(logic, action, l.Nodes())
	}
	return model.Node{}, false
}

// ref is one reference of a write: a name and the ID stored next to it, and
// whether this write set each.
type ref struct {
	name, id               string
	nameWritten, idWritten bool
}

// idOnly says the write sets the ID and not the name next to it (an omitted
// name, or the stored one): the ID decides, so it must name something.
func (r ref) idOnly() bool { return r.idWritten && r.id != "" && !(r.nameWritten && r.name != "") }

// choose resolves r. A written name wins over the ID next to it; an ID
// written without its name decides (rewriteCallTargets refuses one that
// names nothing); a write that changes neither keeps a stored ID (keep is
// set when that ID names nothing: the name decides then, as for a step
// stored before IDs). A reference without an ID gets one from its name.
func (r ref) choose(byName, byID func(string) (model.Node, bool)) (n model.Node, found, keep bool) {
	switch {
	case r.nameWritten && r.name != "":
		n, found = byName(r.name)
	case r.idOnly():
		n, found = byID(r.id)
	case r.nameWritten:
		// The name was cleared: the call names nothing.
	case r.id != "":
		n, found = byID(r.id)
		keep = !found
	default:
		n, found = byName(r.name)
	}
	return n, found, keep
}

// apply sets the name and ID of a resolved reference: the ID of what it
// resolved to, and the current name unless this write set the name (as a
// slug or as the ID). Nothing found removes the ID.
func (r ref) apply(n model.Node, found bool) (name, id string) {
	if !found {
		return r.name, ""
	}
	name = r.name
	if !(r.nameWritten && r.name != "") && name != n.ID {
		name = nodeName(n)
	}
	return name, n.ID
}

// rewriteCallTargets stores targetId and actionId for a step.call write (see
// the comment at the top of this file), resolving against the graph as the
// change has it at this operation. A config the write leaves as it was (a
// restore validating its own nodes, an empty patch) is returned byte for
// byte, so a restore keeps the snapshot's semantic hash.
func rewriteCallTargets(n model.Node, m ModelView) (json.RawMessage, error) {
	var cfg map[string]any
	if err := decodeJSON(n.Config, &cfg); err != nil {
		return nil, err
	}
	var old map[string]any
	stored, existed := m.Node(n.ID)
	if existed {
		if decodeJSON(stored.Config, &old) == nil && reflect.DeepEqual(cfg, old) {
			return n.Config, nil
		}
	}
	now, was := stepCallFields(cfg), stepCallFields(old)
	next := now

	target := ref{now.Target, now.TargetID, !existed || now.Target != was.Target, now.TargetID != was.TargetID}
	if _, ok := blockByID(now.TargetID, m); target.idOnly() && !ok {
		return nil, fmt.Errorf("/targetId: %q names no block. Set target to the slug of the block to call; the platform fills targetId.", now.TargetID)
	}
	callee, found, keep := target.choose(
		func(name string) (model.Node, bool) { return resolveBlock(n.ParentID, now.Port, name, m) },
		func(id string) (model.Node, bool) { return blockByID(id, m) })
	if keep {
		return n.Config, nil
	}
	next.Target, next.TargetID = target.apply(callee, found)
	next.ActionID = ""
	if found && callee.Kind == "logic" {
		// A new callee makes the action written: its stored ID was a
		// trigger of another block, and is not written by this write.
		moved := callee.ID != was.TargetID
		action := ref{now.Action, now.ActionID, !existed || moved || now.Action != was.Action, now.ActionID != was.ActionID}
		if _, ok := triggerByID(callee.ID, now.ActionID, m); action.idOnly() && !ok {
			return nil, fmt.Errorf("/actionId: %q names no trigger of logic block %q. Set action to the slug of its trigger; the platform fills actionId.", now.ActionID, nodeName(callee))
		}
		trigger, ok, keepAction := action.choose(
			func(name string) (model.Node, bool) { return resolveTrigger(callee.ID, name, m) },
			func(id string) (model.Node, bool) { return triggerByID(callee.ID, id, m) })
		if keepAction {
			next.ActionID = now.ActionID
		} else {
			next.Action, next.ActionID = action.apply(trigger, ok)
		}
	}
	if next == now {
		return n.Config, nil
	}
	setCallFields(cfg, next)
	return json.Marshal(cfg)
}

// targetName is how the M6 check and its messages name the block a call
// reaches: its ID while that names a block, else target.
func targetName(c stepCall) string { return cmp.Or(c.TargetID, c.Target) }

// callIdentity is what a call reaches in a graph: the block by node ID and,
// for a logic block, the trigger by node ID, with the port and table. A name
// that resolves to nothing stands for itself ("name:" and the name), and so
// does a data or integration action, which is a verb.
type callIdentity struct{ port, block, trigger, table string }

// unresolved says an identity part is a name that named nothing.
func unresolved(part string) bool { return strings.HasPrefix(part, "name:") }

// identityOf resolves step.call c of logic block logic in graph m: targetId
// while it names a block, else the one edge the call matches, else a
// top-level block of nodes by ID or slug; then actionId while it names a
// trigger of that block, else a trigger by ID or slug.
func identityOf(logic string, c stepCall, m ModelView, nodes []model.Node) callIdentity {
	c = currentCall(c, m)
	id := callIdentity{port: c.Port, block: "name:" + c.Target, trigger: "name:" + c.Action, table: c.Table}
	block := c.TargetID
	if block == "" {
		if found := matches(logic, c, m); len(found) == 1 {
			block = found[0].target.ID
		} else if c.Target != "" {
			for _, t := range nodes {
				if t.ParentID == "" && (t.ID == c.Target || t.Slug == c.Target) {
					block = t.ID
					break
				}
			}
		}
	}
	b, ok := m.Node(block)
	if block == "" || !ok {
		return id
	}
	id.block = block
	if b.Kind != "logic" {
		return id
	}
	if c.ActionID != "" {
		id.trigger = c.ActionID
	} else if t, ok := findTrigger(block, c.Action, nodes); ok {
		id.trigger = t.ID
	}
	return id
}

// impliedCallWrites are the fields that a configure of step.call n writes
// beyond its patch: target and targetId are one reference, and so are action
// and actionId. When the block (the trigger) that the step reaches changes,
// both fields of that pair count as written, so a pin on either protects
// the reference (M3). A refresh of a name for the same block or trigger
// changes no choice and counts for nothing. n holds the normalized config;
// m is the graph before the write.
func impliedCallWrites(n model.Node, m ModelView) []string {
	stored, ok := m.Node(n.ID)
	if !ok || stored.Kind != n.Kind {
		return nil
	}
	var nodes []model.Node
	if l, ok := m.(nodeLister); ok {
		nodes = l.Nodes()
	}
	was, now := identityOf(stored.ParentID, stepCallOf(stored), m, nodes), identityOf(n.ParentID, stepCallOf(n), m, nodes)
	var out []string
	if was.block != now.block {
		out = append(out, "/target", "/targetId")
	}
	if was.trigger != now.trigger {
		out = append(out, "/action", "/actionId")
	}
	return out
}
