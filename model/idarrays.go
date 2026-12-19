package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/internal/fieldpath"
	"github.com/pressly/goose/v3"
)

// Provenance inside id-keyed arrays (design section 5, M3). A merge patch
// replaces an array whole, but an array whose items all carry a stable id
// (package fieldpath) is a set of items, and its provenance belongs to the
// items' leaves, named by id: "/tables/~[t1]/columns/~[c1]/name". The leaves
// such a write sets are found by comparing the array before and after, item
// by item:
//
//   - a changed leaf of an item both hold is one leaf;
//   - an added item is all of its leaves, so the writer owns each of them and
//     a later edit of one field by someone else is recorded for that field;
//   - a removed item is one deleting leaf at the item's path;
//   - the order of the items is not provenance: an order-only change sets no
//     leaf, is never a proposal and moves no pin.
//
// An array without ids stays one leaf, as before. A row at the path of an
// id-keyed array itself (an empty array written whole, or a row from before
// version 5) holds no pin of its own: expandedRows spreads it over the
// leaves of the items it covered, on the first write into the array and in
// the version 5 migration.

// idPair is fieldpath.Pair: whether a write of nw over old is compared item
// by item.
func idPair(old any, oldOK bool, nw []any) bool { return fieldpath.Pair(old, oldOK, nw) }

// diffLeaves is fieldpath.Diff as leaves.
func diffLeaves(path string, old any, oldOK bool, nw any, newOK bool) []leaf {
	var out []leaf
	for _, l := range fieldpath.Diff(path, old, oldOK, nw, newOK) {
		out = append(out, leaf{Path: l.Path, Delete: l.Delete})
	}
	return out
}

// splitArrayLeaves separates the patch leaves that write an id-keyed array
// (judged on merged, the config the patch gives) from the others.
func splitArrayLeaves(ls []leaf, old, merged map[string]any) (plain, arrays []leaf) {
	for _, l := range ls {
		if !l.Delete {
			nv, _ := getAt(merged, l.Path)
			if a, ok := nv.([]any); ok {
				if ov, ook := getAt(old, l.Path); idPair(ov, ook, a) {
					arrays = append(arrays, l)
					continue
				}
			}
		}
		plain = append(plain, l)
	}
	return plain, arrays
}

// arrayWrites turns the id-keyed array leaves of a patch into the leaves the
// write changes, comparing old with the normalized config: a default the
// registry fills in an item is not a change, and in an added item it belongs
// to the writer (M3: an explicit write owns the defaults inside its items).
func arrayWrites(arrays []leaf, old map[string]any, normalized []byte) ([]leaf, error) {
	if len(arrays) == 0 {
		return nil, nil
	}
	norm, err := parseObject(normalized)
	if err != nil {
		return nil, err
	}
	var out []leaf
	for _, l := range arrays {
		nv, nok := getAt(norm, l.Path)
		ov, ook := getAt(old, l.Path)
		if a, isArray := nv.([]any); !nok || !isArray || !idPair(ov, ook, a) {
			out = append(out, leaf{Path: l.Path})
			continue
		}
		out = append(out, diffLeaves(l.Path, ov, ook, nv, true)...)
	}
	return out, nil
}

// isItemPath reports whether p names an array item by id.
func isItemPath(p string) bool {
	segs, err := fieldpath.Split(p)
	return err == nil && segs[len(segs)-1].IsID
}

// sortLeaves sorts leaves by path, for deterministic rows.
func sortLeaves(ls []leaf) []leaf {
	slices.SortFunc(ls, func(a, b leaf) int { return strings.Compare(a.Path, b.Path) })
	return ls
}

// expandedRows spreads row r, at the path of an id-keyed array whose value is
// cur, over the leaves of cur's items: the rows its write records now.
//
//   - An llm or default row gives each leaf its source.
//   - A user or agent row that replaced an id-keyed array (or nothing) pins
//     exactly what the choice changed: the leaves that differ from the value
//     it replaced (r.Replaced), each remembering its own replaced value, and
//     a deleting row for each item it removed. A replaced value that had
//     leaves of its own (a removed item, an object) keeps their rows in its
//     Subtree, as recordWrites does, so a reset gives them back. Leaves it
//     did not change go back to their previous source. The previous source
//     of a leaf is its row in r's own Subtree, when the choice swallowed
//     one, else the replaced value's source. With nothing replaced, every
//     leaf is the choice's.
//   - A user or agent row that replaced something else (null, a scalar, a
//     list without ids) pins every leaf, and r itself stays as the anchor of
//     the whole list (anchor is true): only it can reset the list to that
//     value. A row with a Subtree stays as the anchor too, so a reset of the
//     whole list also restores the swallowed rows; when it replaced an
//     id-keyed list its leaves are still compared with that list as above.
//
// The rows are sorted by path and do not include r: the caller deletes r,
// or marks it as an anchor.
func expandedRows(r FieldSource, cur any) (rows []FieldSource, anchor bool) {
	all := diffLeaves(r.Path, nil, false, cur, true)
	if a, _ := cur.([]any); len(a) == 0 {
		all = nil // an empty array has no leaves of its own
	}
	row := func(path string, src Source, rationale string, repl *Replaced) FieldSource {
		return FieldSource{OwnerID: r.OwnerID, Path: path, Source: src, OpID: r.OpID, Rationale: rationale, Replaced: repl}
	}
	var out []FieldSource
	if !r.Source.pinned() {
		for _, l := range all {
			out = append(out, row(l.Path, r.Source, r.Rationale, nil))
		}
		return out, false
	}
	prevSrc, prevWhy := SourceDefault, ""
	var base any
	baseOK := false
	// saved holds the rows the choice swallowed below r (its Subtree), by
	// path: the real sources of the replaced list's fields.
	saved := map[string]ReplacedField{}
	if repl := r.Replaced; repl != nil {
		if repl.Source != "" {
			prevSrc = repl.Source
		}
		prevWhy = repl.Rationale
		if repl.Present {
			v, err := decodeJSON(repl.Value)
			a, isArray := v.([]any)
			if err != nil || !isArray || !fieldpath.IDKeyed(a) {
				anchor = true
			} else {
				base, baseOK = a, true
			}
		}
		anchor = anchor || len(repl.Subtree) > 0
		for _, s := range repl.Subtree {
			saved[s.Path] = s
		}
	}
	if !baseOK {
		// Nothing id-keyed to compare with: every leaf is the choice's.
		for _, l := range all {
			out = append(out, row(l.Path, r.Source, r.Rationale, &Replaced{Source: prevSrc, Rationale: prevWhy}))
		}
		return out, anchor
	}
	// prev is the provenance a leaf of the replaced list had: its saved row,
	// else the replaced value's source.
	prev := func(p string) (Source, string, *Replaced) {
		if s, ok := saved[p]; ok {
			return s.Source, s.Rationale, s.Replaced
		}
		return prevSrc, prevWhy, nil
	}
	changed := slices.DeleteFunc(diffLeaves(r.Path, base, baseOK, cur, true), func(l leaf) bool { return l.Path == r.Path })
	for _, c := range changed {
		src, why, earlier := prev(c.Path)
		repl := &Replaced{Source: src, Rationale: why}
		if src.pinned() && earlier != nil {
			// Keep the llm or default value, not an earlier choice.
			e := *earlier
			repl = &e
		} else if v, ok := getAt(base, strings.TrimPrefix(c.Path, r.Path)); ok {
			repl.Present, repl.Value = true, canonicalJSON(v)
			if sub := diffLeaves(c.Path, nil, false, v, true); len(sub) > 0 && sub[0].Path != c.Path {
				// The value had fields of its own: they are the subtree, as
				// recordWrites keeps it, with their saved rows where the
				// choice swallowed them, and the path itself had no row.
				if _, own := saved[c.Path]; !own {
					repl.Source, repl.Rationale = SourceDefault, ""
				}
				for _, s := range sub {
					ssrc, swhy, srepl := prev(s.Path)
					repl.Subtree = append(repl.Subtree, ReplacedField{Path: s.Path, Source: ssrc, OpID: r.OpID, Rationale: swhy, Replaced: srepl})
				}
			}
		}
		out = append(out, row(c.Path, r.Source, r.Rationale, repl))
	}
	for _, l := range all {
		mine := false
		for _, c := range changed {
			if overlaps(c.Path, l.Path) {
				mine = true
				break
			}
		}
		if !mine {
			src, why, earlier := prev(l.Path)
			out = append(out, row(l.Path, src, why, earlier))
		}
	}
	slices.SortFunc(out, func(a, b FieldSource) int { return strings.Compare(a.Path, b.Path) })
	return out, anchor
}

// isAnchor reports whether r is the anchor row of an id-keyed list.
func isAnchor(r FieldSource) bool { return r.Replaced != nil && r.Replaced.Anchor }

type execer interface {
	queryer
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

// insertRows inserts provenance rows. A row that already exists at a path
// wins: it is finer or newer than the one being spread.
func insertRows(ctx context.Context, db execer, rows []FieldSource) error {
	for _, e := range rows {
		var repl any
		if e.Replaced != nil {
			b, err := json.Marshal(e.Replaced)
			if err != nil {
				return err
			}
			repl = string(b)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO field_source (owner_id, path, source, op_id, rationale, replaced) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(owner_id, path) DO NOTHING`, e.OwnerID, e.Path, string(e.Source), e.OpID, nullable(e.Rationale), repl); err != nil {
			return err
		}
	}
	return nil
}

// expandArrayRow replaces row r by expandedRows, or keeps r as an anchor.
func expandArrayRow(ctx context.Context, db execer, r FieldSource, cur any) error {
	rows, anchor := expandedRows(r, cur)
	if err := insertRows(ctx, db, rows); err != nil {
		return err
	}
	if anchor {
		repl := *r.Replaced
		repl.Anchor = true
		b, err := json.Marshal(repl)
		if err != nil {
			return err
		}
		_, err = db.ExecContext(ctx, `UPDATE field_source SET replaced = ? WHERE owner_id = ? AND path = ?`, string(b), r.OwnerID, r.Path)
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM field_source WHERE owner_id = ? AND path = ?`, r.OwnerID, r.Path)
	return err
}

// expandArrayRows prepares the rows of owner for a write whose leaves go
// into items of id-keyed lists, before pins are checked and writes recorded:
//
//   - a row at the path of an id-keyed list of old (not yet an anchor) is
//     expanded by expandedRows;
//   - an llm or default row at the path of an item old holds (a removed item
//     that a reset brought back) is spread over the item's leaves, so a
//     write to one field keeps the others' sources.
func (a *applier) expandArrayRows(owner string, old map[string]any, leaves []leaf) error {
	if len(leaves) == 0 {
		return nil
	}
	rows, err := listFieldSources(a.ctx, a.tx, owner)
	if err != nil {
		return err
	}
	for _, r := range rows {
		below := false
		for _, l := range leaves {
			if strings.HasPrefix(l.Path, r.Path+"/") {
				below = true
				break
			}
		}
		cur, ok := getAt(old, r.Path)
		if !below || !ok || isAnchor(r) {
			continue
		}
		if arr, isArray := cur.([]any); isArray && fieldpath.IDKeyed(arr) {
			if err := expandArrayRow(a.ctx, a.tx, r, cur); err != nil {
				return err
			}
			continue
		}
		if isItemPath(r.Path) && !r.Source.pinned() {
			var spread []FieldSource
			for _, l := range diffLeaves(r.Path, nil, false, cur, true) {
				spread = append(spread, FieldSource{OwnerID: owner, Path: l.Path, Source: r.Source, OpID: r.OpID, Rationale: r.Rationale})
			}
			if err := insertRows(a.ctx, a.tx, spread); err != nil {
				return err
			}
			if err := a.exec(`DELETE FROM field_source WHERE owner_id = ? AND path = ?`, owner, r.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

// idProvenanceMigration is schema version 5: it expands every provenance row
// that sits at the path of an id-keyed array (a whole-array row written
// before paths went into arrays) by expandedRows, so a person's edit of one
// column no longer pins the whole tables list, and none of their choices is
// dropped: a user or agent row that replaced no id-keyed list stays as the
// list's reset anchor. Rows whose expansion is empty (an empty array with
// nothing it replaced) stay; the next write into the array expands them. It is
// deterministic and idempotent, and commits one transaction per project.
var idProvenanceMigration = goose.NewGoMigration(5, &goose.GoFunc{RunDB: expandAllProjects}, &goose.GoFunc{})

func expandAllProjects(ctx context.Context, db *sql.DB) error {
	projects, err := projectIDs(ctx, db)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if err := expandProject(ctx, db, p); err != nil {
			return fmt.Errorf("model: expand provenance of project %s: %w", p, err)
		}
	}
	return nil
}

func projectIDs(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM project ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func expandProject(ctx context.Context, db *sql.DB, project string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, config FROM node WHERE project_id = ?
		UNION ALL SELECT id, config FROM edge WHERE project_id = ? ORDER BY 1`, project, project)
	if err != nil {
		return err
	}
	configs := map[string]string{}
	var owners []string
	for rows.Next() {
		var id, cfg string
		if err := rows.Scan(&id, &cfg); err != nil {
			rows.Close()
			return err
		}
		owners, configs[id] = append(owners, id), cfg
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, owner := range owners {
		cfg := mustObject(configs[owner])
		srcs, err := listFieldSources(ctx, tx, owner)
		if err != nil {
			return err
		}
		for _, r := range srcs {
			cur, ok := getAt(cfg, r.Path)
			if arr, isArray := cur.([]any); !ok || !isArray || !fieldpath.IDKeyed(arr) || isAnchor(r) {
				continue
			}
			if spread, _ := expandedRows(r, cur); len(spread) == 0 {
				continue
			}
			if err := expandArrayRow(ctx, tx, r, cur); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
