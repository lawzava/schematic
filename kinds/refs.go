package kinds

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/model"
)

// Column refs name another column as table.column by names, or the users
// entity of a connected users block as <users slug>.user. resolveRef is the
// one resolution rule, for the compiler and for the edit-time check.
//
// The check runs once per change, on its final graph, against the graph from
// before the change (checkRefs, from ValidateChange): a ref the change writes
// must resolve, and a ref that resolved before must still resolve. A ref the
// change leaves as it was and that did not resolve before is left to the
// compiler, so models stored before this check keep loading and editing. A
// whole-model replacement (restore) is checked on its own graph only.
// Within an operation, a working ref follows a rename of its table or column,
// which keep their stable IDs (design 7), when the new names can be written as
// a ref (followRefRenames).

type refColumn struct {
	ID, Name string
	Primary  bool
	Ref      *string
}

type refTable struct {
	ID, Name string
	Columns  []refColumn
}

func refTables(raw json.RawMessage) []refTable {
	var cfg struct{ Tables []refTable }
	_ = json.Unmarshal(raw, &cfg)
	return cfg.Tables
}

// refTarget is what a ref resolves to: a column by stable IDs, or a users
// block by node ID.
type refTarget struct{ tableID, columnID, nodeID string }

// resolveRef splits ref at its first "." into table and column. A table of
// owner's block wins, matched by SQLite name, and then the column must exist
// in it. Otherwise "<slug>.user" names a users block owner connects to
// through its identity port.
func resolveRef(owner, ref string, tables []refTable, m ModelView) (refTarget, bool) {
	tableName, columnName, ok := strings.Cut(ref, ".")
	if !ok {
		return refTarget{}, false
	}
	for _, t := range tables {
		if sqliteName(t.Name) != sqliteName(tableName) {
			continue
		}
		for _, c := range t.Columns {
			if sqliteName(c.Name) == sqliteName(columnName) {
				return refTarget{tableID: t.ID, columnID: c.ID}, true
			}
		}
		return refTarget{}, false
	}
	if sqliteName(columnName) != "user" {
		return refTarget{}, false
	}
	// The built-in user entity has no configurable table/column IDs. Its
	// connected users block is the stable reference identity.
	for _, e := range m.Edges() {
		if e.FromNode != owner || e.FromPort != "identity" || e.ToPort != "identity" {
			continue
		}
		if target, exists := m.Node(e.ToNode); exists && target.Kind == "users" && sqliteName(target.Slug) == sqliteName(tableName) {
			return refTarget{nodeID: target.ID}, true
		}
	}
	return refTarget{}, false
}

func hasTable(tables []refTable, name string) bool {
	for _, t := range tables {
		if sqliteName(t.Name) == sqliteName(name) {
			return true
		}
	}
	return false
}

func findByID(tables []refTable, tableID, columnID string) (refTable, refColumn, bool) {
	for _, t := range tables {
		if t.ID != tableID {
			continue
		}
		for _, c := range t.Columns {
			if c.ID == columnID {
				return t, c, true
			}
		}
	}
	return refTable{}, refColumn{}, false
}

// refExample is the name form of an ID-form ref, or else a primary column of
// the block, so the message shows a ref that works here.
func refExample(tables []refTable, ref string) string {
	tableID, columnID, _ := strings.Cut(ref, ".")
	if t, c, ok := findByID(tables, tableID, columnID); ok {
		return t.Name + "." + c.Name
	}
	for _, t := range tables {
		for _, c := range t.Columns {
			if c.Primary {
				return t.Name + "." + c.Name
			}
		}
	}
	return "customers.id"
}

func connectedUsers(owner string, m ModelView) []string {
	var slugs []string
	for _, e := range m.Edges() {
		if e.FromNode != owner || e.FromPort != "identity" || e.ToPort != "identity" {
			continue
		}
		if target, ok := m.Node(e.ToNode); ok && target.Kind == "users" {
			slugs = append(slugs, target.Slug)
		}
	}
	return slugs
}

func usersRefProblem(owner, ref string, m ModelView) string {
	if slugs := connectedUsers(owner, m); len(slugs) > 0 {
		return fmt.Sprintf("Reference %q names no connected users block. Use %s.user for the connected users block, or table.column for a table column.", ref, slugs[0])
	}
	return fmt.Sprintf("Reference %q names no connected users block. Connect the data block's identity port to a users block and use <users slug>.user, or use table.column for a table column.", ref)
}

// refsByColumn maps each referencing column, by its table and column IDs, to
// its ref.
func refsByColumn(tables []refTable) map[[2]string]string {
	out := map[[2]string]string{}
	for _, t := range tables {
		for _, c := range t.Columns {
			if c.Ref != nil {
				out[[2]string{t.ID, c.ID}] = *c.Ref
			}
		}
	}
	return out
}

// checkRefs checks the refs of data node n in the final graph after against
// the graph before the change. In a replacement (restore) a ref only has to
// resolve in the final graph, apart from bad refs kept from before; stable
// IDs are matched across the change only for live edits.
func checkRefs(n model.Node, before, after ModelView, replace bool) []Problem {
	tables := refTables(n.Config)
	var old []refTable
	if b, ok := before.Node(n.ID); ok && b.Kind == n.Kind {
		old = refTables(b.Config)
	}
	stored := refsByColumn(old)
	var problems []Problem
	add := func(i, j int, message string) {
		problems = append(problems, Problem{NodeID: n.ID, Path: fmt.Sprintf("/tables/%d/columns/%d/ref", i, j), Message: message})
	}
	for i, t := range tables {
		for j, c := range t.Columns {
			if c.Ref == nil {
				continue
			}
			ref := *c.Ref
			now, resolves := resolveRef(n.ID, ref, tables, after)
			if previous, ok := stored[[2]string{t.ID, c.ID}]; ok && previous == ref {
				was, resolved := resolveRef(n.ID, ref, old, before)
				switch {
				case !resolved, resolves && now == was:
					// Unchanged, or already bad before this change.
				case replace || was.nodeID != "":
					// A replacement stands on its own graph, and a users ref
					// names its block by slug: resolving there is enough.
					if !resolves {
						add(i, j, newRefProblem(n.ID, ref, tables, after))
					}
				default:
					nt, nc, exists := findByID(tables, was.tableID, was.columnID)
					if !exists {
						add(i, j, fmt.Sprintf("Reference %q names a column this edit removes. Change or remove the reference in the same edit.", ref))
						continue
					}
					name := nt.Name + "." + nc.Name
					if target, ok := resolveRef(n.ID, name, tables, after); ok && target == was {
						add(i, j, fmt.Sprintf("Reference %q names a column this edit renames. Use %s.", ref, name))
					} else {
						add(i, j, fmt.Sprintf("Reference %q names a column this edit renames to %s, which a reference cannot name because it splits at the first \".\". Choose names without \".\" or remove the reference.", ref, name))
					}
				}
				continue
			}
			if !resolves {
				add(i, j, newRefProblem(n.ID, ref, tables, after))
			}
		}
	}
	return problems
}

// newRefProblem words a ref that does not resolve in the final graph.
func newRefProblem(owner, ref string, tables []refTable, after ModelView) string {
	tableName, columnName, found := strings.Cut(ref, ".")
	if found && tableName != "" && sqliteName(columnName) == "user" && !hasTable(tables, tableName) {
		return usersRefProblem(owner, ref, after)
	}
	return fmt.Sprintf("Reference %q does not name a table column. Use table.column, for example %s.", ref, refExample(tables, ref))
}

// withRefFollow lets a data block's refs follow renames of their columns.
func withRefFollow(d Definition) Definition {
	d.Rewrite = followRefRenames
	return d
}

// followRefRenames rewrites a ref the operation leaves as stored when the
// operation renamed the table or column it resolved to, and the new names
// resolve to that same column. A config without such a ref is returned byte
// for byte. Anything else is for checkRefs at the end of the change.
func followRefRenames(n model.Node, m ModelView) (json.RawMessage, error) {
	stored, ok := m.Node(n.ID)
	if !ok || n.ID == "" {
		return n.Config, nil
	}
	tables, old := refTables(n.Config), refTables(stored.Config)
	previous := refsByColumn(old)
	type rewrite struct {
		table, column int
		ref           string
	}
	var rewrites []rewrite
	for i, t := range tables {
		for j, c := range t.Columns {
			if c.Ref == nil || previous[[2]string{t.ID, c.ID}] != *c.Ref {
				continue
			}
			was, ok := resolveRef(n.ID, *c.Ref, old, m)
			if !ok || was.nodeID != "" {
				continue
			}
			if now, ok := resolveRef(n.ID, *c.Ref, tables, m); ok && now == was {
				continue
			}
			nt, nc, ok := findByID(tables, was.tableID, was.columnID)
			if !ok {
				continue
			}
			name := nt.Name + "." + nc.Name
			if target, ok := resolveRef(n.ID, name, tables, m); ok && target == was {
				rewrites = append(rewrites, rewrite{i, j, name})
			}
		}
	}
	if len(rewrites) == 0 {
		return n.Config, nil
	}
	var cfg map[string]any
	if err := decodeJSON(n.Config, &cfg); err != nil {
		return nil, err
	}
	// The schema-valid config has these arrays and objects at these indices.
	for _, r := range rewrites {
		cfg["tables"].([]any)[r.table].(map[string]any)["columns"].([]any)[r.column].(map[string]any)["ref"] = r.ref
	}
	return json.Marshal(cfg)
}
