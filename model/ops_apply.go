package model

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// nodeRow is a node as stored.
type nodeRow struct {
	id, parent, kind, slug string
	version                int
	config                 string
}

func (a *applier) node(id string) (nodeRow, error) {
	var n nodeRow
	var parent sql.NullString
	err := a.tx.QueryRowContext(a.ctx, `SELECT id, parent_id, kind, kind_version, slug, config FROM node WHERE id = ? AND project_id = ?`,
		id, a.ch.ProjectID).Scan(&n.id, &parent, &n.kind, &n.version, &n.slug, &n.config)
	if errors.Is(err, sql.ErrNoRows) {
		return n, notFound("node", id)
	}
	n.parent = parent.String
	return n, err
}

// slugTaken reports whether a sibling other than except uses slug.
func (a *applier) slugTaken(parent, slug, except string) (bool, error) {
	var p any
	if parent != "" {
		p = parent
	}
	var n int
	err := a.tx.QueryRowContext(a.ctx, `SELECT COUNT(*) FROM node WHERE project_id = ? AND parent_id IS ? AND slug = ? AND id <> ?`,
		a.ch.ProjectID, p, slug, except).Scan(&n)
	return n > 0, err
}

// edgeRow is an edge as stored.
type edgeRow struct {
	id, from, fromPort, to, toPort string
	config                         string
}

func (a *applier) edge(id string) (edgeRow, error) {
	var e edgeRow
	err := a.tx.QueryRowContext(a.ctx, `SELECT id, from_node, from_port, to_node, to_port, config FROM edge WHERE id = ? AND project_id = ?`,
		id, a.ch.ProjectID).Scan(&e.id, &e.from, &e.fromPort, &e.to, &e.toPort, &e.config)
	if errors.Is(err, sql.ErrNoRows) {
		return e, notFound("edge", id)
	}
	return e, err
}

func (a *applier) portRef(nodeID, port string) (PortRef, error) {
	n, err := a.node(nodeID)
	if err != nil {
		return PortRef{}, err
	}
	return PortRef{NodeID: n.id, Kind: n.kind, KindVersion: n.version, Port: port}, nil
}

func (a *applier) validateNode(n nodeRow, config []byte) ([]byte, error) {
	if a.rep != nil {
		// A replacement validates every node against the final graph
		// (validateFinal).
		return config, nil
	}
	v := &transactionView{a: a}
	cfg, err := a.s.validator.ValidateNode(Node{ID: n.id, ParentID: n.parent, Kind: n.kind, KindVersion: n.version, Config: config}, v)
	if v.err != nil {
		return nil, v.err
	}
	if err != nil {
		return nil, a.invalid(err)
	}
	return cfg, nil
}

// validateFinal validates a replacement's final model: every node and every
// edge of the project, the ones it kept as well as the ones it wrote, against
// the complete graph, and stores the normalized configs.
func (a *applier) validateFinal() error {
	if a.rep == nil {
		return nil
	}
	rep := a.rep
	a.rep = nil // validateNode validates for real from here
	defer func() { a.rep = rep }()
	ids, err := a.column(`SELECT id FROM node WHERE project_id = ? ORDER BY id`, a.ch.ProjectID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		n, err := a.node(id)
		if err != nil {
			return err
		}
		normalized, err := a.validateNode(n, []byte(n.config))
		if err != nil {
			return fmt.Errorf("node %s: %w", id, err)
		}
		if err := a.exec(`UPDATE node SET config = ? WHERE id = ?`, string(normalized), id); err != nil {
			return err
		}
	}
	edges, err := a.column(`SELECT id FROM edge WHERE project_id = ? ORDER BY id`, a.ch.ProjectID)
	if err != nil {
		return err
	}
	for _, id := range edges {
		e, err := a.edge(id)
		if err != nil {
			return err
		}
		normalized, err := a.validateEdge(e, []byte(e.config))
		if err != nil {
			return fmt.Errorf("edge %s: %w", id, err)
		}
		if err := a.exec(`UPDATE edge SET config = ? WHERE id = ?`, string(normalized), id); err != nil {
			return err
		}
	}
	return nil
}

func (a *applier) validateEdge(e edgeRow, config []byte) ([]byte, error) {
	from, err := a.portRef(e.from, e.fromPort)
	if err != nil {
		return nil, err
	}
	to, err := a.portRef(e.to, e.toPort)
	if err != nil {
		return nil, err
	}
	v := &transactionView{a: a}
	validate := a.s.validator.ValidateEdge
	if validator, ok := a.s.validator.(ChangeValidator); ok {
		validate = validator.ValidateEdgeWrite
	}
	cfg, err := validate(Edge{ID: e.id, FromNode: e.from, FromPort: e.fromPort, ToNode: e.to, ToPort: e.toPort, Config: config}, from, to, v)
	if v.err != nil {
		return nil, v.err
	}
	if err != nil {
		return nil, a.invalid(err)
	}
	return cfg, nil
}

// --- nodes ---

func (o NodeAdd) apply(a *applier) error {
	var err error
	if o.ID, err = a.newID(o.ID); err != nil {
		return err
	}
	if o.KindVersion == 0 {
		o.KindVersion = 1
	}
	if o.DisplayName == "" {
		o.DisplayName = o.Slug
	}
	cfg, _ := parseObject(o.Config) // checked by check()
	o.Config = canonicalJSON(cfg)
	a.resolved = o

	if taken, err := a.idTaken(o.ID); err != nil {
		return err
	} else if taken {
		return fmt.Errorf("%w: id %s", ErrDuplicate, o.ID)
	}
	if o.Parent != "" {
		if _, err := a.node(o.Parent); err != nil {
			return err
		}
	}
	if taken, err := a.slugTaken(o.Parent, o.Slug, ""); err != nil {
		return err
	} else if taken {
		return fmt.Errorf("%w: slug %q", ErrDuplicate, o.Slug)
	}
	normalized, err := a.validateNode(nodeRow{id: o.ID, parent: o.Parent, kind: o.Kind, version: o.KindVersion}, o.Config)
	if err != nil {
		return err
	}
	if _, err := a.tx.ExecContext(a.ctx, `INSERT INTO node (id, project_id, parent_id, kind, kind_version, slug, display_name, intent, config)
		VALUES (?, ?, ?, ?, ?, ?, ?, '', ?)`,
		o.ID, a.ch.ProjectID, nullable(o.Parent), o.Kind, o.KindVersion, o.Slug, o.DisplayName, string(normalized)); err != nil {
		return err
	}
	leaves, err := a.newConfigLeaves(o.ID, cfg, normalized)
	if err != nil {
		return err
	}
	return a.recordNormalized(o.ID, map[string]any{}, leaves, o.Config, normalized)
}

func (o NodeRemove) apply(a *applier) error {
	if _, err := a.node(o.ID); err != nil {
		return err
	}
	// The node, then its descendants breadth first.
	nodes := []string{o.ID}
	for i := 0; i < len(nodes); i++ {
		ids, err := a.column(`SELECT id FROM node WHERE parent_id = ?`, nodes[i])
		if err != nil {
			return err
		}
		nodes = append(nodes, ids...)
	}
	seen := map[string]bool{}
	var edges []string
	for _, n := range nodes {
		ids, err := a.column(`SELECT id FROM edge WHERE from_node = ? OR to_node = ?`, n, n)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				edges = append(edges, id)
			}
		}
	}
	// Removal drops every field below the node, so it is a change to each
	// pinned one.
	if err := a.checkPinnedOwners(append(append([]string{}, nodes...), edges...)); err != nil {
		return err
	}
	for _, e := range edges {
		if err := a.exec(`DELETE FROM field_source WHERE owner_id = ?`, e); err != nil {
			return err
		}
		if err := a.exec(`DELETE FROM edge WHERE id = ?`, e); err != nil {
			return err
		}
		a.extra = append(a.extra, edgeKey(e))
	}
	// Children before parents, for the parent_id foreign key.
	for i := len(nodes) - 1; i >= 0; i-- {
		n := nodes[i]
		for _, q := range []string{
			`DELETE FROM layout WHERE node_id = ?`,
			`DELETE FROM note WHERE node_id = ?`,
			`DELETE FROM override WHERE node_id = ?`,
			`DELETE FROM field_source WHERE owner_id = ?`,
			`DELETE FROM node WHERE id = ?`,
		} {
			if err := a.exec(q, n); err != nil {
				return err
			}
		}
		a.extra = append(a.extra, nodeKey(n))
	}
	return nil
}

func (o NodeRename) apply(a *applier) error {
	n, err := a.node(o.ID)
	if err != nil {
		return err
	}
	if taken, err := a.slugTaken(n.parent, o.Slug, o.ID); err != nil {
		return err
	} else if taken {
		return fmt.Errorf("%w: slug %q", ErrDuplicate, o.Slug)
	}
	if o.DisplayName == "" {
		return a.exec(`UPDATE node SET slug = ? WHERE id = ?`, o.Slug, o.ID)
	}
	return a.exec(`UPDATE node SET slug = ?, display_name = ? WHERE id = ?`, o.Slug, o.DisplayName, o.ID)
}

func (o NodeSetIntent) apply(a *applier) error {
	if _, err := a.node(o.ID); err != nil {
		return err
	}
	return a.exec(`UPDATE node SET intent = ? WHERE id = ?`, o.Text, o.ID)
}

func (o NodeConfigure) apply(a *applier) error {
	n, err := a.node(o.ID)
	if err != nil {
		return err
	}
	patch, _ := decodeJSON(o.Patch) // checked by check()
	o.Patch = canonicalJSON(patch)
	a.resolved = o
	old, err := parseObject(json.RawMessage(n.config))
	if err != nil {
		return fmt.Errorf("model: corrupt config of node %s: %w", n.id, err)
	}
	merged := mergePatch(mustObject(n.config), patch)
	plain, arrays := splitArrayLeaves(patchLeaves(patch), old, merged.(map[string]any))
	if err := a.checkPinned(n.id, plain); err != nil {
		return err
	}
	cfg := canonicalJSON(merged)
	normalized, err := a.validateNode(n, cfg)
	if err != nil {
		return err
	}
	leaves, err := a.arrayLeaves(n.id, old, plain, arrays, normalized)
	if err != nil {
		return err
	}
	// Fields the write changes through normalization (one of a name and
	// ID pair) are the actor's writes too: checked against pins, recorded.
	implied, err := a.impliedLeaves(n, normalized, leaves)
	if err != nil {
		return err
	}
	if err := a.checkPinned(n.id, implied); err != nil {
		return err
	}
	if err := a.exec(`UPDATE node SET config = ? WHERE id = ?`, string(normalized), n.id); err != nil {
		return err
	}
	return a.recordNormalized(n.id, old, append(leaves, implied...), cfg, normalized)
}

// arrayLeaves completes the leaves of a write once its normalized config is
// known: the id-keyed array leaves become the item leaves they change
// (idarrays.go), whole-array rows below which they land are expanded, and
// they are checked against pins. It returns every leaf of the write.
func (a *applier) arrayLeaves(owner string, old map[string]any, plain, arrays []leaf, normalized []byte) ([]leaf, error) {
	items, err := arrayWrites(arrays, old, normalized)
	if err != nil {
		return nil, err
	}
	if err := a.expandArrayRows(owner, old, items); err != nil {
		return nil, err
	}
	if err := a.checkPinned(owner, items); err != nil {
		return nil, err
	}
	return sortLeaves(append(append([]leaf{}, plain...), items...)), nil
}

// newConfigLeaves are the leaves of a whole new config, cfg, written over
// nothing.
func (a *applier) newConfigLeaves(owner string, cfg map[string]any, normalized []byte) ([]leaf, error) {
	plain, arrays := splitArrayLeaves(configLeaves(cfg), map[string]any{}, cfg)
	return a.arrayLeaves(owner, map[string]any{}, plain, arrays, normalized)
}

// mustObject parses stored config, which was validated when written.
func mustObject(s string) map[string]any {
	m, err := parseObject(json.RawMessage(s))
	if err != nil {
		return map[string]any{}
	}
	return m
}

// --- edges ---

func (o EdgeConnect) apply(a *applier) error {
	var err error
	if o.ID, err = a.newID(o.ID); err != nil {
		return err
	}
	cfg, _ := parseObject(o.Config) // checked by check()
	o.Config = canonicalJSON(cfg)
	a.resolved = o
	if taken, err := a.idTaken(o.ID); err != nil {
		return err
	} else if taken {
		return fmt.Errorf("%w: id %s", ErrDuplicate, o.ID)
	}
	e := edgeRow{id: o.ID, from: o.From, fromPort: o.FromPort, to: o.To, toPort: o.ToPort}
	normalized, err := a.validateEdge(e, o.Config)
	if err != nil {
		return err
	}
	if err := a.exec(`INSERT INTO edge (id, project_id, from_node, from_port, to_node, to_port, config) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		o.ID, a.ch.ProjectID, o.From, o.FromPort, o.To, o.ToPort, string(normalized)); err != nil {
		return err
	}
	leaves, err := a.newConfigLeaves(o.ID, cfg, normalized)
	if err != nil {
		return err
	}
	return a.recordNormalized(o.ID, map[string]any{}, leaves, o.Config, normalized)
}

func (o EdgeConfigure) apply(a *applier) error {
	e, err := a.edge(o.ID)
	if err != nil {
		return err
	}
	patch, _ := decodeJSON(o.Patch)
	o.Patch = canonicalJSON(patch)
	a.resolved = o
	old := mustObject(e.config)
	merged := mergePatch(mustObject(e.config), patch)
	plain, arrays := splitArrayLeaves(patchLeaves(patch), old, merged.(map[string]any))
	if err := a.checkPinned(e.id, plain); err != nil {
		return err
	}
	cfg := canonicalJSON(merged)
	normalized, err := a.validateEdge(e, cfg)
	if err != nil {
		return err
	}
	leaves, err := a.arrayLeaves(e.id, old, plain, arrays, normalized)
	if err != nil {
		return err
	}
	if err := a.exec(`UPDATE edge SET config = ? WHERE id = ?`, string(normalized), e.id); err != nil {
		return err
	}
	return a.recordNormalized(e.id, old, leaves, cfg, normalized)
}

func (o EdgeDisconnect) apply(a *applier) error {
	e, err := a.edge(o.ID)
	if err != nil {
		return err
	}
	a.owner = e.from
	if err := a.checkPinnedOwners([]string{o.ID}); err != nil {
		return err
	}
	if err := a.exec(`DELETE FROM field_source WHERE owner_id = ?`, o.ID); err != nil {
		return err
	}
	return a.exec(`DELETE FROM edge WHERE id = ?`, o.ID)
}

// --- notes, ink, layout: presentation and memory, never semantic ---

func (o NoteAdd) apply(a *applier) error {
	var err error
	if o.ID, err = a.newID(o.ID); err != nil {
		return err
	}
	a.resolved = o
	if _, err := a.node(o.NodeID); err != nil {
		return err
	}
	var n int
	if err := a.tx.QueryRowContext(a.ctx, `SELECT COUNT(*) FROM note WHERE id = ?`, o.ID).Scan(&n); err != nil {
		return err
	} else if n > 0 {
		return fmt.Errorf("%w: id %s", ErrDuplicate, o.ID)
	}
	ac := a.ch.Actor
	return a.exec(`INSERT INTO note (id, node_id, actor_type, actor_id, session_id, body, created_at, resolved) VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
		o.ID, o.NodeID, string(ac.Type), nullable(ac.ID), nullable(ac.Session), o.Body, a.now)
}

func (o NoteResolve) apply(a *applier) error {
	r, err := a.tx.ExecContext(a.ctx, `UPDATE note SET resolved = 1 WHERE id = ? AND node_id IN (SELECT id FROM node WHERE project_id = ?)`,
		o.ID, a.ch.ProjectID)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFound("note", o.ID)
	}
	return nil
}

func (o InkAdd) apply(a *applier) error {
	var err error
	if o.ID, err = a.newID(o.ID); err != nil {
		return err
	}
	v, _ := decodeJSON(o.Strokes) // checked by check()
	o.Strokes = canonicalJSON(v)
	a.resolved = o
	var n int
	if err := a.tx.QueryRowContext(a.ctx, `SELECT COUNT(*) FROM ink WHERE id = ?`, o.ID).Scan(&n); err != nil {
		return err
	} else if n > 0 {
		return fmt.Errorf("%w: id %s", ErrDuplicate, o.ID)
	}
	return a.exec(`INSERT INTO ink (id, project_id, strokes) VALUES (?, ?, ?)`, o.ID, a.ch.ProjectID, string(o.Strokes))
}

func (o InkRemove) apply(a *applier) error {
	r, err := a.tx.ExecContext(a.ctx, `DELETE FROM ink WHERE id = ? AND project_id = ?`, o.ID, a.ch.ProjectID)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return notFound("ink", o.ID)
	}
	return nil
}

func (o LayoutSet) apply(a *applier) error {
	if _, err := a.node(o.NodeID); err != nil {
		return err
	}
	return a.exec(`INSERT INTO layout (node_id, x, y, w, h, collapsed) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET x = excluded.x, y = excluded.y, w = excluded.w, h = excluded.h, collapsed = excluded.collapsed`,
		o.NodeID, o.X, o.Y, o.W, o.H, o.Collapsed)
}

// --- small helpers ---

func (a *applier) exec(q string, args ...any) error {
	_, err := a.tx.ExecContext(a.ctx, q, args...)
	return err
}

func (a *applier) column(q string, args ...any) ([]string, error) {
	rows, err := a.tx.QueryContext(a.ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
