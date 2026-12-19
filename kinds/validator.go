package kinds

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/model"
)

// Validator adapts the registry to transactional model validation.
type Validator struct{ registry *Registry }

var _ model.Validator = (*Validator)(nil)
var _ model.ChangeValidator = (*Validator)(nil)
var _ model.ImpliedWriter = (*Validator)(nil)
var _ model.PathPairer = (*Validator)(nil)

// PairedPaths names the fixed partner of a step.call reference field:
// target and targetId, action and actionId (call_target.go). A reset of one
// resets the other.
func (v *Validator) PairedPaths(n model.Node, path string) []string {
	if n.Kind != "step.call" {
		return nil
	}
	if p, ok := callPairs[path]; ok {
		return []string{p}
	}
	return nil
}

// ImpliedWrites reports the fields a configure writes beyond its patch:
// for a step.call, the other field of a name and ID pair whose block or
// trigger the write changes (impliedCallWrites).
func (v *Validator) ImpliedWrites(n model.Node, m model.ModelView) []string {
	if n.Kind != "step.call" || m == nil {
		return nil
	}
	return impliedCallWrites(n, m)
}

func NewValidator(r *Registry) *Validator { return &Validator{registry: r} }
func (v *Validator) ValidateNode(n model.Node, m model.ModelView) (json.RawMessage, error) {
	if v == nil || v.registry == nil {
		return nil, fmt.Errorf("Kind registry is not configured.")
	}
	if m == nil {
		m = emptyModelView{}
	}
	problems := v.registry.Validate(n, m)
	if len(problems) > 0 {
		return nil, problemError(problems)
	}
	parentKind := ""
	if n.ParentID != "" {
		p, ok := m.Node(n.ParentID)
		if !ok {
			return nil, fmt.Errorf("Parent block %q does not exist.", n.ParentID)
		}
		parentKind = p.Kind
	}
	if err := v.registry.ValidateParent(n.Kind, n.KindVersion, parentKind); err != nil {
		return nil, err
	}
	cfg, err := v.registry.Config(n.Kind, n.KindVersion, n.Config)
	if err != nil {
		return nil, err
	}
	if k, ok := v.registry.entries[n.Kind].kind.(rewriter); ok {
		n.Config = cfg
		return k.rewrite(n, m)
	}
	return cfg, nil
}
func problemError(problems []Problem) error {
	messages := make([]string, len(problems))
	for i, p := range problems {
		messages[i] = p.Message
		if p.Path != "" {
			messages[i] = p.Path + ": " + p.Message
		}
	}
	return fmt.Errorf("%s", strings.Join(messages, "\n"))
}
func (v *Validator) ValidateEdge(e model.Edge, from, to model.PortRef, m model.ModelView) (json.RawMessage, error) {
	return v.validateEdge(e, from, to, m, true)
}

// ValidateEdgeWrite checks the edge's own fields immediately. Table references
// are checked by ValidateChange after all coordinated node/edge edits run.
func (v *Validator) ValidateEdgeWrite(e model.Edge, from, to model.PortRef, m model.ModelView) (json.RawMessage, error) {
	return v.validateEdge(e, from, to, m, false)
}

func (v *Validator) validateEdge(e model.Edge, from, to model.PortRef, m model.ModelView, checkTables bool) (json.RawMessage, error) {
	if v == nil || v.registry == nil {
		return nil, fmt.Errorf("Kind registry is not configured.")
	}
	if err := v.registry.ValidateEdge(from, to, e.Config); err != nil {
		return nil, err
	}
	if from.NodeID != "" && from.NodeID == to.NodeID {
		return nil, fmt.Errorf("Cannot connect a node to itself.")
	}
	if m != nil {
		for _, other := range m.Edges() {
			if other.ID != e.ID && other.FromNode == from.NodeID && other.FromPort == from.Port && other.ToNode == to.NodeID && other.ToPort == to.Port {
				return nil, fmt.Errorf("These ports are already connected.")
			}
		}
		start, ok := m.Node(from.NodeID)
		if !ok {
			return nil, fmt.Errorf("Source node does not exist.")
		}
		end, ok := m.Node(to.NodeID)
		if !ok {
			return nil, fmt.Errorf("Destination node does not exist.")
		}
		if start.ParentID != end.ParentID && (start.ParentID != "" || end.ParentID != "") {
			return nil, fmt.Errorf("Content edges must connect children of the same parent block.")
		}
		port, _ := v.registry.port(from)
		if checkTables && port.Capability == "data-api" {
			var cfg struct{ Tables []string }
			var target struct{ Tables []struct{ Name string } }
			if len(e.Config) > 0 {
				if err := json.Unmarshal(e.Config, &cfg); err != nil {
					return nil, err
				}
			}
			if err := json.Unmarshal(end.Config, &target); err != nil {
				return nil, fmt.Errorf("Cannot read destination data tables.")
			}
			names := map[string]bool{}
			for _, t := range target.Tables {
				names[sqliteName(t.Name)] = true
			}
			for i, t := range cfg.Tables {
				if !names[sqliteName(t)] {
					return nil, fmt.Errorf("/tables/%d: Table %q does not exist in the destination data block.", i, t)
				}
			}
		}
	}
	if len(e.Config) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return append(json.RawMessage(nil), e.Config...), nil
}

// ValidateChange rechecks references against the final transaction graph. This
// also covers surviving event triggers when their source or connection is gone,
// and data column refs, compared with the graph before the change (checkRefs).
func (v *Validator) ValidateChange(nodes []model.Node, before, m model.ModelView, replacement bool) error {
	if before == nil {
		before = emptyModelView{}
	}
	for _, e := range m.Edges() {
		start, ok := m.Node(e.FromNode)
		if !ok {
			return fmt.Errorf("edge %s /from: Source node does not exist.", e.ID)
		}
		end, ok := m.Node(e.ToNode)
		if !ok {
			return fmt.Errorf("edge %s /to: Destination node does not exist.", e.ID)
		}
		from := model.PortRef{NodeID: start.ID, Kind: start.Kind, KindVersion: start.KindVersion, Port: e.FromPort}
		to := model.PortRef{NodeID: end.ID, Kind: end.Kind, KindVersion: end.KindVersion, Port: e.ToPort}
		if _, err := v.ValidateEdge(e, from, to, m); err != nil {
			return fmt.Errorf("edge %s %w", e.ID, err)
		}
	}
	var callBefore, callAfter ModelView
	var beforeNodes []model.Node
	for _, n := range nodes {
		if n.Kind == "step.call" && callAfter == nil {
			callBefore, callAfter = cacheEdges(before), cacheEdges(m)
			// The triggers a call ran before the change (actionProblem).
			if l, ok := before.(interface{ Nodes() []model.Node }); ok {
				beforeNodes = l.Nodes()
			}
		}
	}
	// A restore stands on its own graph, like the M6 call check below: a
	// snapshot taken before the table name check may hold a clash, and the
	// SQLite plan refuses the clashing tables.
	var tableNames map[string][]Problem
	if !replacement {
		tableNames = checkTableNames(nodes, before)
	}
	for _, n := range nodes {
		if n.Kind == "trigger.event" {
			if _, err := v.ValidateNode(n, m); err != nil {
				return fmt.Errorf("node %s %w", n.ID, err)
			}
		}
		if n.Kind == "data" {
			if problems := checkRefs(n, before, m, replacement); len(problems) > 0 {
				return fmt.Errorf("node %s %w", n.ID, problemError(problems))
			}
			if problems := tableNames[n.ID]; len(problems) > 0 {
				return fmt.Errorf("node %s %w", n.ID, problemError(problems))
			}
		}
		if problems := checkExpressions(n, before); len(problems) > 0 {
			return fmt.Errorf("node %s %w", n.ID, problemError(problems))
		}
		// A restore keeps the overlap check: no runtime layer refuses two
		// triggers that match one path (Caddy orders routes by resource key).
		if problems := checkHTTPPath(n, nodes, before); len(problems) > 0 {
			return fmt.Errorf("node %s %w", n.ID, problemError(problems))
		}
		// The M6 call check does not apply to a restore, which stands on its
		// own graph: a snapshot taken before the check may hold a step without
		// its edge, and the executor refuses such a call when it runs.
		if replacement {
			continue
		}
		if problems := checkCall(n, nodes, beforeNodes, callBefore, callAfter); len(problems) > 0 {
			return fmt.Errorf("node %s %w", n.ID, problemError(problems))
		}
	}
	return nil
}
