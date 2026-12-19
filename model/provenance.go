package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Field provenance (design section 5). Every config field written through an
// operation gets a field_source row naming who set it. The row of a user or
// agent choice also keeps the llm or default value it displaced in `replaced`,
// as JSON (see Replaced), so that reset can restore it.

type queryer interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func listFieldSources(ctx context.Context, db queryer, owner string) ([]FieldSource, error) {
	rows, err := db.QueryContext(ctx, `SELECT owner_id, path, source, op_id, COALESCE(rationale,''), replaced
		FROM field_source WHERE owner_id = ? ORDER BY path`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FieldSource{}
	for rows.Next() {
		var fs FieldSource
		var src string
		var repl sql.NullString
		if err := rows.Scan(&fs.OwnerID, &fs.Path, &src, &fs.OpID, &fs.Rationale, &repl); err != nil {
			return nil, err
		}
		fs.Source = Source(src)
		if repl.Valid {
			fs.Replaced = new(Replaced)
			if err := json.Unmarshal([]byte(repl.String), fs.Replaced); err != nil {
				return nil, fmt.Errorf("model: corrupt replaced value of %s%s: %w", fs.OwnerID, fs.Path, err)
			}
		}
		out = append(out, fs)
	}
	return out, rows.Err()
}

// FieldSources returns the provenance rows of a node or edge, ordered by path.
func (s *Store) FieldSources(ctx context.Context, ownerID string) ([]FieldSource, error) {
	return listFieldSources(ctx, s.db, ownerID)
}

// checkPinned enforces rule 2: an LLM change may not overwrite a field whose
// source is user or agent. A write overlaps a pinned field when it hits the
// field itself or an ancestor or descendant of it (replacing or deleting an
// object replaces everything below). It returns a *ProposalError listing the
// pinned fields; Apply attaches the change.
func (a *applier) checkPinned(owner string, leaves []leaf) error {
	if a.ch.Actor.Type != ActorLLM {
		return nil
	}
	rows, err := listFieldSources(a.ctx, a.tx, owner)
	if err != nil {
		return err
	}
	var hit []FieldRef
	for _, r := range rows {
		if !r.Source.pinned() {
			continue
		}
		for _, l := range leaves {
			if overlaps(r.Path, l.Path) && !(isAnchor(r) && strings.HasPrefix(l.Path, r.Path+"/")) {
				// An anchor pins the list as a whole, not its items.
				hit = append(hit, FieldRef{OwnerID: owner, Path: r.Path, Source: r.Source})
				break
			}
		}
	}
	if len(hit) > 0 {
		return &ProposalError{Fields: hit}
	}
	return nil
}

// checkPinnedOwners is checkPinned for removing whole nodes or edges: every
// user or agent field of every listed owner counts. Removing a node also
// removes its descendants and attached edges, so callers list all of them.
// The decision: an LLM removal that would drop any pinned field is a
// proposal, however deep the field sits.
func (a *applier) checkPinnedOwners(owners []string) error {
	if a.ch.Actor.Type != ActorLLM {
		return nil
	}
	var hit []FieldRef
	for _, owner := range owners {
		rows, err := listFieldSources(a.ctx, a.tx, owner)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Source.pinned() {
				hit = append(hit, FieldRef{OwnerID: owner, Path: r.Path, Source: r.Source})
			}
		}
	}
	if len(hit) > 0 {
		return &ProposalError{Fields: hit}
	}
	return nil
}

// recordWrites updates provenance after a merge patch was applied to a config
// that held old before. leaves are the fields the patch wrote.
func (a *applier) recordWrites(owner string, old map[string]any, leaves []leaf) error {
	if len(leaves) == 0 {
		return nil
	}
	rows, err := listFieldSources(a.ctx, a.tx, owner)
	if err != nil {
		return err
	}
	byPath := map[string]FieldSource{}
	for _, r := range rows {
		byPath[r.Path] = r
	}
	src := sourceOf(a.ch.Actor.Type)
	for _, l := range leaves {
		oldVal, present := getAt(old, l.Path)
		prev, hadRow := byPath[l.Path]
		if l.Delete && !present && !hadRow {
			continue // deleting what was never there
		}

		var repl *Replaced
		if src.pinned() {
			switch {
			case hadRow && prev.Source.pinned() && prev.Replaced != nil:
				r := *prev.Replaced // keep the llm or default value, not the previous choice
				r.Anchor = false    // a whole new value: no longer an anchor
				repl = &r
			default:
				repl = &Replaced{Present: present, Source: SourceDefault}
				if present {
					repl.Value = canonicalJSON(oldVal)
				}
				if hadRow {
					repl.Source, repl.Rationale = prev.Source, prev.Rationale
				}
				for _, r := range rows {
					if _, live := byPath[r.Path]; live && strings.HasPrefix(r.Path, l.Path+"/") {
						repl.Subtree = append(repl.Subtree, ReplacedField{r.Path, r.Source, r.OpID, r.Rationale, r.Replaced})
					}
				}
			}
		}
		for _, r := range rows {
			if r.Path == l.Path {
				continue
			}
			if _, live := byPath[r.Path]; !live || !overlaps(r.Path, l.Path) {
				continue
			}
			if isAnchor(r) && strings.HasPrefix(l.Path, r.Path+"/") {
				continue // the list's anchor stays for a reset of the whole list
			}
			// A non-pinned row at an item's path here is an item the LLM
			// removed, written again now (expandArrayRows spread the rows of
			// items that exist): it describes a value that is gone, so it is
			// dropped below, never turned into a pin on the whole item.
			if strings.HasPrefix(l.Path, r.Path+"/") && src.pinned() && !(isItemPath(r.Path) && !r.Source.pinned()) {
				// A user or agent write below an ancestor row refines that
				// ancestor's value. A pinned ancestor stays as it is, so
				// reset of the ancestor still restores what it displaced. An
				// LLM or default ancestor becomes a pinned row that remembers
				// the value it held, with the same effect.
				if r.Source.pinned() {
					continue
				}
				av, apresent := getAt(old, r.Path)
				ar := &Replaced{Present: apresent, Source: r.Source, Rationale: r.Rationale}
				if apresent {
					ar.Value = canonicalJSON(av)
				}
				b, err := json.Marshal(ar)
				if err != nil {
					return err
				}
				if err := a.exec(`UPDATE field_source SET source = ?, op_id = ?, rationale = ?, replaced = ? WHERE owner_id = ? AND path = ?`,
					string(src), a.opID, nullable(a.ch.Rationale), string(b), owner, r.Path); err != nil {
					return err
				}
				byPath[r.Path] = FieldSource{OwnerID: owner, Path: r.Path, Source: src, OpID: a.opID, Rationale: a.ch.Rationale, Replaced: ar}
				continue
			}
			// Other overlapping rows describe values that are gone now.
			if err := a.exec(`DELETE FROM field_source WHERE owner_id = ? AND path = ?`, owner, r.Path); err != nil {
				return err
			}
			delete(byPath, r.Path)
		}
		var replJSON any
		if repl != nil {
			b, err := json.Marshal(repl)
			if err != nil {
				return err
			}
			replJSON = string(b)
		}
		if err := a.exec(`INSERT INTO field_source (owner_id, path, source, op_id, rationale, replaced) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(owner_id, path) DO UPDATE SET source = excluded.source, op_id = excluded.op_id,
			rationale = excluded.rationale, replaced = excluded.replaced`,
			owner, l.Path, string(src), a.opID, nullable(a.ch.Rationale), replJSON); err != nil {
			return err
		}
		byPath[l.Path] = FieldSource{OwnerID: owner, Path: l.Path, Source: src, Rationale: a.ch.Rationale, Replaced: repl}
	}
	return nil
}

// apply restores the value a user or agent choice replaced (rule 3). The
// restored value gets back the source it had. If the field did not exist
// before the choice, reset removes it.
func (o FieldReset) apply(a *applier) error {
	var (
		key      string
		config   string
		table    string
		validate func([]byte) ([]byte, error)
		partners func(map[string]any, []FieldSource) ([]FieldSource, error) // reset with the path (resetPartners)
	)
	if n, err := a.node(o.OwnerID); err == nil {
		key, config, table = nodeKey(n.id), n.config, "node"
		validate = func(cfg []byte) ([]byte, error) { return a.validateNode(n, cfg) }
		partners = func(cfg map[string]any, rows []FieldSource) ([]FieldSource, error) {
			return a.resetPartners(n, o.Path, cfg, rows)
		}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	} else if e, err := a.edge(o.OwnerID); err == nil {
		key, config, table = edgeKey(e.id), e.config, "edge"
		validate = func(cfg []byte) ([]byte, error) { return a.validateEdge(e, cfg) }
	} else if errors.Is(err, ErrNotFound) {
		return notFound("node or edge", o.OwnerID)
	} else {
		return err
	}

	rows, err := listFieldSources(a.ctx, a.tx, o.OwnerID)
	if err != nil {
		return err
	}
	var row *FieldSource
	for i := range rows {
		if rows[i].Path == o.Path {
			row = &rows[i]
		}
	}
	if row != nil && row.Source.pinned() {
		if err := a.checkPinned(o.OwnerID, []leaf{{Path: o.Path}}); err != nil {
			return err
		}
	}
	if row == nil || !row.Source.pinned() {
		return fmt.Errorf("%w: %s%s has no user or agent choice to reset", ErrInvalid, o.OwnerID, o.Path)
	}
	repl := row.Replaced
	if repl == nil {
		repl = &Replaced{Source: SourceDefault}
	}

	cfg := mustObject(config)
	if repl.Present {
		v, err := decodeJSON(repl.Value)
		if err != nil {
			return fmt.Errorf("model: corrupt replaced value of %s%s: %w", o.OwnerID, o.Path, err)
		}
		err = setAt(cfg, o.Path, v)
		if err != nil {
			return err
		}
	} else if err := deleteAt(cfg, o.Path); err != nil {
		return err
	}
	var paired []FieldSource
	if partners != nil {
		if paired, err = partners(cfg, rows); err != nil {
			return err
		}
	}
	out := canonicalJSON(cfg)
	normalized, err := validate(out)
	if err != nil {
		return err
	}
	if err := a.exec(`UPDATE `+table+` SET config = ? WHERE id = ?`, string(normalized), o.OwnerID); err != nil {
		return err
	}
	for _, r := range rows {
		// Only rows below the reset path go; an ancestor's row still stands.
		if strings.HasPrefix(r.Path, o.Path+"/") {
			if err := a.exec(`DELETE FROM field_source WHERE owner_id = ? AND path = ?`, o.OwnerID, r.Path); err != nil {
				return err
			}
		}
	}
	// A default value whose parts had their own sources is described by those
	// rows alone.
	if repl.Present && !(repl.Source == SourceDefault && len(repl.Subtree) > 0) {
		err = a.exec(`UPDATE field_source SET source = ?, op_id = ?, rationale = ?, replaced = NULL WHERE owner_id = ? AND path = ?`,
			string(repl.Source), a.opID, nullable(repl.Rationale), o.OwnerID, o.Path)
	} else {
		err = a.exec(`DELETE FROM field_source WHERE owner_id = ? AND path = ?`, o.OwnerID, o.Path)
	}
	if err != nil {
		return err
	}
	if repl.Present {
		for _, sf := range repl.Subtree {
			var replJSON any
			if sf.Replaced != nil {
				b, err := json.Marshal(sf.Replaced)
				if err != nil {
					return err
				}
				replJSON = string(b)
			}
			if err := a.exec(`INSERT OR REPLACE INTO field_source (owner_id, path, source, op_id, rationale, replaced) VALUES (?, ?, ?, ?, ?, ?)`,
				o.OwnerID, sf.Path, string(sf.Source), sf.OpID, nullable(sf.Rationale), replJSON); err != nil {
				return err
			}
		}
	}
	if err := a.restoreSources(paired); err != nil {
		return err
	}
	if err := a.recordNormalized(o.OwnerID, mustObject(config), nil, out, normalized); err != nil {
		return err
	}
	a.extra = append(a.extra, key+"/config"+o.Path)
	return nil
}
