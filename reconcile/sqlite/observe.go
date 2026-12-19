package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
)

type state struct {
	owned  map[string]resource
	tables map[string]bool
	// Table SQL and unmanaged objects are inspected before a rebuild; silently
	// losing triggers, external indexes or unknown constraints is never allowed.
	schema       map[string]string
	unmanaged    map[string]string
	savedHash    map[string]string
	physicalName map[string]string
}

var quotedSQL = regexp.MustCompile("'(''|[^'])*'|\"(\"\"|[^\"])*\"|`(``|[^`])*`|\\[[^]]*\\]|--[^\\n]*|/\\*(?s:.*?)\\*/")
var sqlTokens = regexp.MustCompile(quotedSQL.String() + `|[\pL_][\pL\pN_$]*|\.`)
var unsupportedSQL = regexp.MustCompile(`(?i)\b(CHECK|COLLATE|GENERATED|AUTOINCREMENT|WITHOUT|STRICT|CONFLICT|DEFERRABLE)\b`)

func (s state) ordered() []resource {
	out := make([]resource, 0, len(s.owned))
	for _, r := range s.owned {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b resource) int { return strings.Compare(a.Key, b.Key) })
	return out
}
func observe(ctx context.Context, tx *sql.Tx) (state, error) {
	s := state{owned: map[string]resource{}, tables: map[string]bool{}, schema: map[string]string{}, unmanaged: map[string]string{}, savedHash: map[string]string{}, physicalName: map[string]string{}}
	rows, err := tx.QueryContext(ctx, `SELECT name,sql FROM sqlite_schema WHERE type='table' ORDER BY name`)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var name string
		var ddl sql.NullString
		if err = rows.Scan(&name, &ddl); err != nil {
			rows.Close()
			return s, err
		}
		s.tables[name] = true
		s.schema[name] = ddl.String
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	if !s.tables[metadata] {
		return s, nil
	}
	rows, err = tx.QueryContext(ctx, `SELECT resource_key, table_id, table_name, owner, spec_hash, spec_json FROM _schematic_owned ORDER BY resource_key`)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var key, id, name, owner, h, raw string
		if err = rows.Scan(&key, &id, &name, &owner, &h, &raw); err != nil {
			rows.Close()
			return s, err
		}
		r, parseErr := parseResource(key, owner, raw)
		if parseErr != nil || r.table.ID != id || r.table.Name != name || specHash([]byte(raw)) != h {
			rows.Close()
			return s, fmt.Errorf("invalid ownership metadata for %s", key)
		}
		s.owned[key] = r
		s.savedHash[key] = h
		s.physicalName[key] = name
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	// All saved identities are loaded before resolving real foreign-key names.
	for _, r := range s.ordered() {
		if !s.tables[r.table.Name] {
			continue
		}
		live, err := observeTable(ctx, tx, r, s)
		if err != nil {
			return s, err
		}
		s.owned[r.Key] = live
	}
	return s, observeDependencies(ctx, tx, s)
}

// Conservatively track identifier references, including through other views.
// SQL literals and comments are excluded; unknown expressions stay protected.
func observeDependencies(ctx context.Context, tx *sql.Tx, s state) error {
	type object struct {
		kind, name, table string
		identifiers       map[string]bool
	}
	var objects []object
	rows, err := tx.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE type IN ('view','trigger') ORDER BY name,type`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var obj object
		var ddl string
		if err := rows.Scan(&obj.kind, &obj.name, &obj.table, &ddl); err != nil {
			return err
		}
		obj.identifiers = map[string]bool{}
		if obj.kind == "trigger" {
			obj.identifiers[strings.ToLower(obj.table)] = true
		}
		var previous string
		for _, token := range sqlTokens.FindAllString(ddl, -1) {
			if strings.HasPrefix(token, "--") || strings.HasPrefix(token, "/*") {
				continue
			}
			name := token
			switch token[0] {
			case '\'':
				// SQLite also accepts single-quoted table names in these positions.
				if previous != "from" && previous != "join" && previous != "update" && previous != "into" && previous != "." {
					previous = token
					continue
				}
				name = strings.ReplaceAll(token[1:len(token)-1], "''", "'")
			case '"':
				name = strings.ReplaceAll(token[1:len(token)-1], `""`, `"`)
			case '`':
				name = strings.ReplaceAll(token[1:len(token)-1], "``", "`")
			case '[':
				name = token[1 : len(token)-1]
			}
			obj.identifiers[strings.ToLower(name)] = true
			previous = strings.ToLower(token)
		}
		objects = append(objects, obj)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range s.ordered() {
		dependencies := map[string]bool{strings.ToLower(r.table.Name): true}
		for changed := true; changed; {
			changed = false
			for _, obj := range objects {
				if obj.kind != "view" || dependencies[strings.ToLower(obj.name)] {
					continue
				}
				for name := range dependencies {
					if obj.identifiers[name] {
						dependencies[strings.ToLower(obj.name)] = true
						changed = true
						break
					}
				}
			}
		}
		for _, obj := range objects {
			for name := range dependencies {
				if obj.identifiers[name] {
					s.unmanaged[r.table.Name] = obj.kind + " " + obj.name
					break
				}
			}
			if s.unmanaged[r.table.Name] != "" {
				break
			}
		}
	}
	return nil
}

func parseResource(key, owner, raw string) (resource, error) {
	return parse(compile.Resource{Key: key, Kind: kind, Owner: owner, Spec: json.RawMessage(raw), Safety: &compile.Safety{DataBearing: true}})
}
func observeTable(ctx context.Context, tx *sql.Tx, r resource, s state) (resource, error) {
	t := r.table
	// These features are not emitted by the compiler and cannot be reconstructed
	// from its spec. Refuse a drifted table instead of dropping those features.
	if feature := unsupportedSQL.FindString(quotedSQL.ReplaceAllString(s.schema[t.Name], " ")); feature != "" {
		return r, fmt.Errorf("owned table %s has unsupported schema drift: %s", t.Name, feature)
	}
	live := t
	live.Columns = nil
	live.Indexes = nil
	rows, err := tx.QueryContext(ctx, "PRAGMA table_xinfo("+quote(t.Name)+")")
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var cid, notNull, pk, hidden int
		var name, typ string
		var d sql.NullString
		if err = rows.Scan(&cid, &name, &typ, &notNull, &d, &pk, &hidden); err != nil {
			rows.Close()
			return r, err
		}
		if hidden != 0 || pk > 1 {
			rows.Close()
			return r, fmt.Errorf("unsupported generated column or composite primary key in %s", t.Name)
		}
		c := column{ID: "observed:" + name, Name: name, Type: strings.ToUpper(typ), Nullable: notNull == 0, Primary: pk != 0}
		for _, saved := range t.Columns {
			if saved.Name == name {
				c.ID = saved.ID
				if saved.Ref != nil && saved.Ref.NodeID != "" {
					c.Ref = saved.Ref
				}
				break
			}
		}
		if d.Valid {
			c.Default, _ = json.Marshal(d.String)
		}
		live.Columns = append(live.Columns, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	type liveIndex struct {
		name, origin    string
		unique, partial int
	}
	var indexes []liveIndex
	rows, err = tx.QueryContext(ctx, "PRAGMA index_list("+quote(t.Name)+")")
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var seq int
		var idx liveIndex
		if err = rows.Scan(&seq, &idx.name, &idx.unique, &idx.origin, &idx.partial); err != nil {
			rows.Close()
			return r, err
		}
		indexes = append(indexes, idx)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	for _, idx := range indexes {
		var cols []indexColumn
		expression := false
		rows, err = tx.QueryContext(ctx, "PRAGMA index_info("+quote(idx.name)+")")
		if err != nil {
			return r, err
		}
		for rows.Next() {
			var seq, cid int
			var name sql.NullString
			if err = rows.Scan(&seq, &cid, &name); err != nil {
				rows.Close()
				return r, err
			}
			expression = expression || !name.Valid || cid < 0
			for _, c := range live.Columns {
				if name.Valid && c.Name == name.String {
					cols = append(cols, indexColumn{ID: c.ID, Name: c.Name})
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return r, err
		}
		switch idx.origin {
		case "pk":
			continue
		case "u":
			if len(cols) != 1 {
				return r, fmt.Errorf("unsupported composite unique constraint on %s", t.Name)
			}
			for i := range live.Columns {
				if live.Columns[i].ID == cols[0].ID {
					live.Columns[i].Unique = true
				}
			}
		default:
			found := false
			for _, saved := range t.Indexes {
				if indexName(r.Key, saved.ID) == idx.name {
					if idx.partial != 0 || expression || len(cols) == 0 {
						return r, fmt.Errorf("unsupported partial/expression index drift on %s", t.Name)
					}
					saved.Unique = idx.unique != 0
					saved.Columns = cols
					live.Indexes = append(live.Indexes, saved)
					found = true
					break
				}
			}
			if !found {
				s.unmanaged[t.Name] = "index " + idx.name
			}
		}
	}
	rows, err = tx.QueryContext(ctx, "PRAGMA foreign_key_list("+quote(t.Name)+")")
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var id, seq int
		var target, from, to, onUpdate, onDelete, match string
		if err = rows.Scan(&id, &seq, &target, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			rows.Close()
			return r, err
		}
		if seq != 0 || onUpdate != "NO ACTION" || onDelete != "NO ACTION" {
			rows.Close()
			return r, fmt.Errorf("unsupported foreign-key drift on %s", t.Name)
		}
		var ref *reference
		for _, dest := range s.owned {
			if dest.table.Name == target {
				for _, col := range dest.table.Columns {
					if col.Name == to {
						ref = &reference{TableID: dest.table.ID, ColumnID: col.ID, Name: target + "." + to}
					}
				}
			}
		}
		if ref == nil {
			rows.Close()
			return r, fmt.Errorf("owned table %s references an unowned or missing table %s", t.Name, target)
		}
		for i := range live.Columns {
			if live.Columns[i].Name == from {
				live.Columns[i].Ref = ref
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	r.table = live
	r.Spec, err = json.Marshal(live)
	return r, err
}
