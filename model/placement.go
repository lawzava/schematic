package model

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"

	"github.com/lawzava/schematic/model/grid"
)

// Every top-level node has a stored layout (issue #103). A change that adds
// one without setting its layout gets it placed here, in the change's
// transaction, after all its operations ran: the first grid cell that comes
// within grid.Margin of no stored layout of the project's top-level nodes, in
// node ID order. Placement is presentation like layout.set: it writes no
// operation row, bumps no revision and stays out of the semantic hash. It is
// derived from the stored layouts at apply time; nothing rebuilds the model
// by replaying the operation log (the log feeds the timeline and the event
// stream only), so no replay has to reproduce it.

// placeUnplaced gives each top-level node of the project without a layout a
// grid cell.
func placeUnplaced(ctx context.Context, tx *sql.Tx, project string) error {
	rows, err := tx.QueryContext(ctx, `SELECT n.id, l.node_id IS NOT NULL, COALESCE(l.x,0), COALESCE(l.y,0), COALESCE(l.w,0), COALESCE(l.h,0)
		FROM node n LEFT JOIN layout l ON l.node_id = n.id
		WHERE n.project_id = ? AND n.parent_id IS NULL ORDER BY n.id`, project)
	if err != nil {
		return err
	}
	var taken []grid.Rect
	var missing []string
	for rows.Next() {
		var id string
		var has bool
		var r grid.Rect
		if err := rows.Scan(&id, &has, &r.X, &r.Y, &r.W, &r.H); err != nil {
			rows.Close()
			return err
		}
		if has {
			taken = append(taken, r.Sized())
		} else {
			missing = append(missing, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i, r := range grid.Place(taken, len(missing)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO layout (node_id, x, y, w, h, collapsed) VALUES (?, ?, ?, ?, ?, 0)`,
			missing[i], r.X, r.Y, r.W, r.H); err != nil {
			return err
		}
	}
	return nil
}

// addsNodes reports whether a change may add a top-level node.
func addsNodes(ch Change) bool {
	for _, op := range ch.Ops {
		if _, ok := op.(NodeAdd); ok {
			return true
		}
	}
	return false
}

// placementMigration is schema version 4: it places the top-level nodes that
// a store from before placement left without a layout, once. It is
// idempotent and commits one transaction per project.
var placementMigration = goose.NewGoMigration(4, &goose.GoFunc{RunDB: placeAllProjects}, &goose.GoFunc{})

func placeAllProjects(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT id FROM project ORDER BY id`)
	if err != nil {
		return err
	}
	var projects []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		projects = append(projects, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range projects {
		if err := placeProject(ctx, db, p); err != nil {
			return fmt.Errorf("model: place nodes of project %s: %w", p, err)
		}
	}
	return nil
}

func placeProject(ctx context.Context, db *sql.DB, project string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := placeUnplaced(ctx, tx, project); err != nil {
		return err
	}
	return tx.Commit()
}
