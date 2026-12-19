package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// CreateProject creates an empty project at revision 0.
func (s *Store) CreateProject(ctx context.Context, name string) (Project, error) {
	if name == "" {
		return Project{}, fmt.Errorf("%w: project needs a name", ErrInvalid)
	}
	id, err := s.ids()
	if err != nil {
		return Project{}, err
	}
	p := Project{ID: id, Name: name, CreatedAt: s.now()}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO project (id, name, head_revision, created_at) VALUES (?, ?, 0, ?)`, p.ID, p.Name, p.CreatedAt); err != nil {
		return Project{}, err
	}
	return p, nil
}

// GetProject returns a project, including its head revision.
func (s *Store) GetProject(ctx context.Context, id string) (Project, error) {
	var p Project
	err := s.db.QueryRowContext(ctx, `SELECT id, name, head_revision, created_at FROM project WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &p.HeadRevision, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	return p, err
}

// ListProjects returns every project, oldest first (creation time, then ID).
func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, head_revision, created_at FROM project ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.HeadRevision, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Snapshot returns the semantic model at the head revision, read in one
// transaction so nodes, edges and revision agree.
func (s *Store) Snapshot(ctx context.Context, projectID string) (*Snapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return snapshotTx(ctx, tx, projectID)
}

// snapshotTx reads the snapshot inside a transaction.
func snapshotTx(ctx context.Context, tx *sql.Tx, projectID string) (*Snapshot, error) {
	snap := &Snapshot{ProjectID: projectID, Nodes: []Node{}, Edges: []Edge{}}
	err := tx.QueryRowContext(ctx, `SELECT head_revision FROM project WHERE id = ?`, projectID).Scan(&snap.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, projectID)
	} else if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, parent_id, kind, kind_version, slug, display_name, intent, config
		FROM node WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		n := Node{ProjectID: projectID}
		var parent sql.NullString
		var cfg string
		if err := rows.Scan(&n.ID, &parent, &n.Kind, &n.KindVersion, &n.Slug, &n.DisplayName, &n.Intent, &cfg); err != nil {
			rows.Close()
			return nil, err
		}
		n.ParentID, n.Config = parent.String, json.RawMessage(cfg)
		snap.Nodes = append(snap.Nodes, n)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT id, from_node, from_port, to_node, to_port, config
		FROM edge WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		e := Edge{ProjectID: projectID}
		var cfg string
		if err := rows.Scan(&e.ID, &e.FromNode, &e.FromPort, &e.ToNode, &e.ToPort, &cfg); err != nil {
			rows.Close()
			return nil, err
		}
		e.Config = json.RawMessage(cfg)
		snap.Edges = append(snap.Edges, e)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return snap, nil
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

// Notes returns a node's notes thread, oldest first.
func (s *Store) Notes(ctx context.Context, nodeID string) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, node_id, actor_type, COALESCE(actor_id,''), COALESCE(session_id,''), body, created_at, resolved
		FROM note WHERE node_id = ? ORDER BY created_at, rowid`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		var n Note
		var at string
		var res int
		if err := rows.Scan(&n.ID, &n.NodeID, &at, &n.Actor.ID, &n.Actor.Session, &n.Body, &n.CreatedAt, &res); err != nil {
			return nil, err
		}
		n.Actor.Type, n.Resolved = ActorType(at), res != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

// NotesForProject returns every note of a project's nodes in one query, ordered
// by node ID and then thread order (oldest first), the same order Notes uses
// per node. A project without notes yields an empty slice.
func (s *Store) NotesForProject(ctx context.Context, projectID string) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.node_id, t.actor_type, COALESCE(t.actor_id,''), COALESCE(t.session_id,''), t.body, t.created_at, t.resolved
		FROM note t JOIN node n ON n.id = t.node_id WHERE n.project_id = ? ORDER BY t.node_id, t.created_at, t.rowid`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		var n Note
		var at string
		var res int
		if err := rows.Scan(&n.ID, &n.NodeID, &at, &n.Actor.ID, &n.Actor.Session, &n.Body, &n.CreatedAt, &res); err != nil {
			return nil, err
		}
		n.Actor.Type, n.Resolved = ActorType(at), res != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

// Layouts returns the layout of every node that has one.
func (s *Store) Layouts(ctx context.Context, projectID string) ([]Layout, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT l.node_id, COALESCE(l.x,0), COALESCE(l.y,0), COALESCE(l.w,0), COALESCE(l.h,0), l.collapsed
		FROM layout l JOIN node n ON n.id = l.node_id WHERE n.project_id = ? ORDER BY l.node_id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Layout{}
	for rows.Next() {
		var l Layout
		var c int
		if err := rows.Scan(&l.NodeID, &l.X, &l.Y, &l.W, &l.H, &c); err != nil {
			return nil, err
		}
		l.Collapsed = c != 0
		out = append(out, l)
	}
	return out, rows.Err()
}

// Ink returns the pen annotations of a project, ordered by ID.
func (s *Store) Ink(ctx context.Context, projectID string) ([]Ink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, strokes FROM ink WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ink{}
	for rows.Next() {
		var i Ink
		var st string
		if err := rows.Scan(&i.ID, &st); err != nil {
			return nil, err
		}
		i.Strokes = json.RawMessage(st)
		out = append(out, i)
	}
	return out, rows.Err()
}

// Timeline returns up to limit op rows with ID greater than afterID, oldest
// first. It is the data behind the actor and session timeline (#36).
func (s *Store) Timeline(ctx context.Context, projectID string, afterID int64, limit int) ([]OpRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, change_id, actor_type, COALESCE(actor_id,''), COALESCE(session_id,''),
		type, payload, base_revision, result_revision, COALESCE(idempotency_key,''), created_at
		FROM op WHERE project_id = ? AND id > ? ORDER BY id LIMIT ?`, projectID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OpRecord{}
	for rows.Next() {
		var r OpRecord
		var at, payload string
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.ChangeID, &at, &r.Actor.ID, &r.Actor.Session,
			&r.Type, &payload, &r.BaseRevision, &r.ResultRevision, &r.IdempotencyKey, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Actor.Type, r.Payload = ActorType(at), json.RawMessage(payload)
		out = append(out, r)
	}
	return out, rows.Err()
}
