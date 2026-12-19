package model

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ModelView exposes the current project's graph inside the change transaction.
// Returned nodes and edges are independent copies; validation cannot write it.
type ModelView interface {
	Node(id string) (Node, bool)
	Edges() []Edge
}

// Validator checks complete merged configs and returns normalized configs with
// registry defaults filled only where absent. An error rejects the whole change.
type Validator interface {
	ValidateNode(n Node, m ModelView) (json.RawMessage, error)
	ValidateEdge(e Edge, from, to PortRef, m ModelView) (json.RawMessage, error)
}

// ChangeValidator separates edge writes from graph checks that need the final
// transaction state, allowing coordinated edits to a block and its references.
// ValidateChange runs before commit; an error rolls back the entire change.
// before is the graph as it was when the change began, m the final graph;
// replacement is set for ApplyReplacement, whose result stands on its own.
type ChangeValidator interface {
	ValidateEdgeWrite(e Edge, from, to PortRef, m ModelView) (json.RawMessage, error)
	ValidateChange(nodes []Node, before, m ModelView, replacement bool) error
}

// ImpliedWriter is an optional part of a Validator. Two config fields can
// name one thing (kinds: a step.call's target and targetId), and
// normalization keeps them in step, so a patch of one changes the other.
// ImpliedWrites returns the config paths whose meaning a configure of node n
// changes beyond the patch's own fields; n holds the normalized config and m
// is the graph before the write. The store treats them as written by the
// actor: pins on them are checked (M3) and their provenance is recorded.
type ImpliedWriter interface {
	ImpliedWrites(n Node, m ModelView) []string
}

// impliedLeaves are the fields that the validator says a write of n changes
// besides leaves, as leaves of normalized (absent: a deletion). They are the
// operation's touches too, so a later change based on an older revision
// conflicts with them (the conflict check and the persisted touches).
func (a *applier) impliedLeaves(n nodeRow, normalized []byte, leaves []leaf) ([]leaf, error) {
	w, ok := a.s.validator.(ImpliedWriter)
	if !ok {
		return nil, nil
	}
	v := &transactionView{a: a}
	paths := w.ImpliedWrites(Node{ID: n.id, ProjectID: a.ch.ProjectID, ParentID: n.parent, Kind: n.kind, KindVersion: n.version, Slug: n.slug, Config: normalized}, v)
	if v.err != nil {
		return nil, v.err
	}
	cfg, err := parseObject(normalized)
	if err != nil {
		return nil, err
	}
	var out []leaf
	for _, p := range paths {
		if slices.ContainsFunc(leaves, func(l leaf) bool { return l.Path == p }) || slices.ContainsFunc(out, func(l leaf) bool { return l.Path == p }) {
			continue
		}
		_, present := getAt(cfg, p)
		out = append(out, leaf{Path: p, Delete: !present})
		a.extra = append(a.extra, nodeKey(n.id)+"/config"+p)
	}
	return out, nil
}

// PathPairer is an optional part of a Validator. Two config fields can name
// one thing (kinds: a step.call's target and targetId, action and actionId).
// PairedPaths returns the fixed partners of path in node n's config, or
// none. A reset of path resets its partners too, value and provenance,
// whatever the reference resolves to, and nothing else.
type PathPairer interface {
	PairedPaths(n Node, path string) []string
}

// resetPartners writes into cfg, the config being reset, the value each
// partner of path (PathPairer) had before its user or agent choice, and
// returns those partners' rows for restoreSources. A partner without such
// a choice is left to normalization.
func (a *applier) resetPartners(n nodeRow, path string, cfg map[string]any, rows []FieldSource) ([]FieldSource, error) {
	w, ok := a.s.validator.(PathPairer)
	if !ok {
		return nil, nil
	}
	var out []FieldSource
	for _, p := range w.PairedPaths(Node{ID: n.id, ProjectID: a.ch.ProjectID, ParentID: n.parent, Kind: n.kind, KindVersion: n.version, Slug: n.slug, Config: json.RawMessage(n.config)}, path) {
		i := slices.IndexFunc(rows, func(r FieldSource) bool { return r.Path == p && r.Source.pinned() })
		if p == path || i < 0 {
			continue
		}
		if err := a.checkPinned(n.id, []leaf{{Path: p}}); err != nil {
			return nil, err
		}
		repl := cmp.Or(rows[i].Replaced, &Replaced{Source: SourceDefault})
		if !repl.Present {
			if err := deleteAt(cfg, p); err != nil {
				return nil, err
			}
		} else if v, err := decodeJSON(repl.Value); err != nil {
			return nil, fmt.Errorf("model: corrupt replaced value of %s%s: %w", n.id, p, err)
		} else if err := setAt(cfg, p, v); err != nil {
			return nil, err
		}
		out = append(out, rows[i])
		a.extra = append(a.extra, nodeKey(n.id)+"/config"+p)
	}
	return out, nil
}

// restoreSources gives each row the source of the value its choice replaced,
// or removes it when the field did not exist before, as FieldReset does for
// the field it resets (rule 3).
func (a *applier) restoreSources(rows []FieldSource) error {
	for _, r := range rows {
		repl := cmp.Or(r.Replaced, &Replaced{Source: SourceDefault})
		var err error
		if repl.Present {
			err = a.exec(`UPDATE field_source SET source = ?, op_id = ?, rationale = ?, replaced = NULL WHERE owner_id = ? AND path = ?`,
				string(repl.Source), a.opID, nullable(repl.Rationale), r.OwnerID, r.Path)
		} else {
			err = a.exec(`DELETE FROM field_source WHERE owner_id = ? AND path = ?`, r.OwnerID, r.Path)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// graphView is a read-only copy of a project's graph.
type graphView struct {
	nodes map[string]Node
	edges []Edge
}

func (g *graphView) Node(id string) (Node, bool) {
	n, ok := g.nodes[id]
	n.Config = slices.Clone(n.Config)
	return n, ok
}

// Nodes returns copies of every node, by ID. A ChangeValidator may read it
// from the graph before the change, for nodes that the change removed.
func (g *graphView) Nodes() []Node {
	out := make([]Node, 0, len(g.nodes))
	for _, id := range slices.Sorted(maps.Keys(g.nodes)) {
		n, _ := g.Node(id)
		out = append(out, n)
	}
	return out
}

func (g *graphView) Edges() []Edge {
	out := slices.Clone(g.edges)
	for i := range out {
		out[i].Config = slices.Clone(out[i].Config)
	}
	return out
}

// captureBefore copies the graph before the change's first operation, for
// ValidateChange. Only a ChangeValidator needs it.
func (a *applier) captureBefore() error {
	if _, ok := a.s.validator.(ChangeValidator); !ok {
		return nil
	}
	ids, err := a.column(`SELECT id FROM node WHERE project_id = ? ORDER BY id`, a.ch.ProjectID)
	if err != nil {
		return err
	}
	v := &transactionView{a: a}
	g := &graphView{nodes: make(map[string]Node, len(ids))}
	for _, id := range ids {
		if n, ok := v.Node(id); ok {
			g.nodes[id] = n
		}
	}
	g.edges = v.Edges()
	if v.err != nil {
		return v.err
	}
	a.before = g
	return nil
}

func (a *applier) validateChange() error {
	validator, ok := a.s.validator.(ChangeValidator)
	if !ok {
		return nil
	}
	if a.before == nil {
		return errors.New("model: graph before the change was not captured")
	}
	ids, err := a.column(`SELECT id FROM node WHERE project_id = ? ORDER BY id`, a.ch.ProjectID)
	if err != nil {
		return err
	}
	v := &transactionView{a: a}
	nodes := make([]Node, 0, len(ids))
	for _, id := range ids {
		if n, ok := v.Node(id); ok {
			nodes = append(nodes, n)
		}
	}
	err = validator.ValidateChange(nodes, a.before, v, a.rep != nil)
	if v.err != nil {
		return v.err
	}
	if err != nil {
		return a.invalid(err)
	}
	return nil
}

// PortRef names one end of an edge.
type PortRef struct {
	NodeID      string
	Kind        string
	KindVersion int
	Port        string
}

// NopValidator accepts configs unchanged when no registry is configured.
type NopValidator struct{}

func (NopValidator) ValidateNode(n Node, _ ModelView) (json.RawMessage, error) { return n.Config, nil }
func (NopValidator) ValidateEdge(e Edge, _, _ PortRef, _ ModelView) (json.RawMessage, error) {
	return e.Config, nil
}

type transactionView struct {
	a   *applier
	err error
}

func (v *transactionView) Node(id string) (Node, bool) {
	n, err := v.a.node(id)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			v.err = err
		}
		return Node{}, false
	}
	return Node{ID: n.id, ProjectID: v.a.ch.ProjectID, ParentID: n.parent, Kind: n.kind, KindVersion: n.version, Slug: n.slug, Config: json.RawMessage(n.config)}, true
}

// Nodes returns every node of the project as the change has it so far, by
// ID. A Validator may read it to find a node by slug (kinds: the block a
// step.call names, written before its edge).
func (v *transactionView) Nodes() []Node {
	rows, err := v.a.tx.QueryContext(v.a.ctx, `SELECT id, COALESCE(parent_id, ''), kind, kind_version, slug, config FROM node WHERE project_id = ? ORDER BY id`, v.a.ch.ProjectID)
	if err != nil {
		v.err = err
		return nil
	}
	defer rows.Close()
	out := []Node{}
	for rows.Next() {
		var n Node
		var cfg string
		if err := rows.Scan(&n.ID, &n.ParentID, &n.Kind, &n.KindVersion, &n.Slug, &cfg); err != nil {
			v.err = err
			return nil
		}
		n.ProjectID, n.Config = v.a.ch.ProjectID, json.RawMessage(cfg)
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		v.err = err
	}
	return out
}

func (v *transactionView) Edges() []Edge {
	rows, err := v.a.tx.QueryContext(v.a.ctx, `SELECT id, from_node, from_port, to_node, to_port, config FROM edge WHERE project_id = ? ORDER BY id`, v.a.ch.ProjectID)
	if err != nil {
		v.err = err
		return nil
	}
	defer rows.Close()
	out := []Edge{}
	for rows.Next() {
		var e Edge
		var cfg string
		if err := rows.Scan(&e.ID, &e.FromNode, &e.FromPort, &e.ToNode, &e.ToPort, &cfg); err != nil {
			v.err = err
			return nil
		}
		e.ProjectID = v.a.ch.ProjectID
		e.Config = json.RawMessage(cfg)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		v.err = err
	}
	return out
}

// defaultPaths finds additions outside existing arrays. An explicit array write
// owns the whole normalized array, including defaults within its elements (M3).
func defaultPaths(before, after any, path string) []string {
	var out []string
	switch a := after.(type) {
	case map[string]any:
		b, _ := before.(map[string]any)
		for k, v := range a {
			childPath := path + "/" + escapePointer(k)
			old, exists := b[k]
			if !exists {
				leaves := configLeaves(v)
				if object, ok := v.(map[string]any); ok && len(object) == 0 {
					out = append(out, childPath)
				}
				for _, l := range leaves {
					out = append(out, childPath+l.Path)
				}
			} else {
				out = append(out, defaultPaths(old, v, childPath)...)
			}
		}
	}
	slices.Sort(out)
	return out
}

// recordNormalized records explicit writes using the existing M3 machinery,
// then attributes additions from validation to the registry, not the actor.
func (a *applier) recordNormalized(owner string, old map[string]any, leaves []leaf, input, normalized []byte) error {
	before, err := parseObject(input)
	if err != nil {
		return err
	}
	after, err := parseObject(normalized)
	if err != nil {
		return err
	}
	defaults := defaultPaths(before, after, "")
	if err := a.recordWrites(owner, old, leaves); err != nil {
		return err
	}
	for _, path := range defaults {
		// An explicit deletion is still an actor's choice, including its pin
		// and replaced value. Refilling a schema default must not erase it.
		if err := a.exec(`INSERT INTO field_source (owner_id, path, source, op_id) VALUES (?, ?, 'default', ?)
   ON CONFLICT(owner_id, path) DO NOTHING`, owner, path, a.opID); err != nil {
			return err
		}
	}
	return nil
}
