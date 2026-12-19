package sqlite

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/internal/sqldefault"
)

const kind = "sqlite.table"
const metadata = "_schematic_owned"

type table struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Columns []column        `json:"columns"`
	Indexes []index         `json:"indexes"`
	Access  json.RawMessage `json:"access,omitempty"`
}
type column struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Type     string          `json:"type"`
	Nullable bool            `json:"nullable"`
	Primary  bool            `json:"primary"`
	Unique   bool            `json:"unique"`
	Default  json.RawMessage `json:"default,omitempty"`
	Ref      *reference      `json:"ref,omitempty"`
}
type reference struct {
	TableID  string `json:"tableId,omitempty"`
	ColumnID string `json:"columnId,omitempty"`
	NodeID   string `json:"nodeId,omitempty"`
	Name     string `json:"name,omitempty"`
}
type index struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Unique  bool          `json:"unique"`
	Columns []indexColumn `json:"columns"`
}
type indexColumn struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type resource struct {
	compile.Resource
	table table
}

// parse reads a resource; its errors start with the resource key.
func parse(r compile.Resource) (resource, error) {
	out, err := parseSpec(r)
	if err != nil {
		return out, fmt.Errorf("%s: %w", r.Key, err)
	}
	return out, nil
}

// parseSpec reads a resource; its errors are about the table alone, so a
// plan can show them on the table's block (reconcile.ResourceErrors).
func parseSpec(r compile.Resource) (resource, error) {
	out := resource{Resource: r}
	if r.Kind != kind || r.Key == "" || r.Owner == "" {
		return out, fmt.Errorf("invalid SQLite resource %q", r.Key)
	}
	if err := json.Unmarshal(r.Spec, &out.table); err != nil {
		return out, err
	}
	t := out.table
	if t.ID == "" || !validName(t.Name) || len(t.Columns) == 0 {
		return out, fmt.Errorf("table %q needs an ID, a name that does not start with sqlite_ or _schematic_, and columns", t.Name)
	}
	ids, names := map[string]bool{}, map[string]bool{}
	primary := 0
	for _, c := range t.Columns {
		switch c.Type {
		case "TEXT", "INTEGER", "REAL", "BLOB":
		default:
			return out, fmt.Errorf("table %s: unsupported SQLite type %q", t.Name, c.Type)
		}
		if c.ID == "" || !validName(c.Name) || ids[c.ID] || names[strings.ToLower(c.Name)] {
			return out, fmt.Errorf("table %s: invalid or duplicate column %q", t.Name, c.Name)
		}
		ids[c.ID], names[strings.ToLower(c.Name)] = true, true
		if c.Primary {
			primary++
		}
		if c.Ref != nil && ((c.Ref.TableID == "") != (c.Ref.ColumnID == "") || (c.Ref.TableID == "" && c.Ref.NodeID == "")) {
			return out, fmt.Errorf("table %s column %s: invalid reference", t.Name, c.Name)
		}
		if _, err := defaultSQL(c.Default); err != nil {
			return out, fmt.Errorf("table %s column %s: %w", t.Name, c.Name, err)
		}
	}
	if primary > 1 {
		return out, fmt.Errorf("table %s: composite primary keys are not in the compiler contract", t.Name)
	}
	idxIDs, idxNames := map[string]bool{}, map[string]bool{}
	for _, idx := range t.Indexes {
		if idx.ID == "" || !validName(idx.Name) || idxIDs[idx.ID] || idxNames[strings.ToLower(idx.Name)] || len(idx.Columns) == 0 {
			return out, fmt.Errorf("table %s: invalid or duplicate index", t.Name)
		}
		idxIDs[idx.ID], idxNames[strings.ToLower(idx.Name)] = true, true
		for _, c := range idx.Columns {
			if !ids[c.ID] {
				return out, fmt.Errorf("table %s: index references unknown column ID %s", t.Name, c.ID)
			}
		}
	}
	return out, nil
}
func validName(s string) bool {
	lower := strings.ToLower(s)
	return s != "" && !strings.ContainsRune(s, 0) && !strings.HasPrefix(lower, "sqlite_") && !strings.HasPrefix(lower, "_schematic_")
}

// foldName is how SQLite compares table names: ASCII letters fold, others
// do not (kinds folds the same way when it checks names at edit time).
func foldName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
func quote(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func literal(s string) string { return `'` + strings.ReplaceAll(s, `'`, `''`) + `'` }
func hash(raw []byte) string  { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }
func specHash(raw []byte) string {
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&v)
	b, _ := json.Marshal(v)
	return hash(b)
}
func indexName(key, id string) string {
	return "_schematic_idx_" + hash([]byte(key + "\x00" + id))[:24]
}

// Compiler defaults are JSON numbers/bools or SQL literal strings. Expressions
// and statement fragments are rejected rather than interpolated into DDL. The
// rule is internal/sqldefault's, which kinds also applies when a default is
// written.
func defaultSQL(raw json.RawMessage) (string, error) { return sqldefault.SQL(raw) }
func columnByID(t table, id string) (column, bool) {
	for _, c := range t.Columns {
		if c.ID == id {
			return c, true
		}
	}
	return column{}, false
}
func refIdentity(r *reference) string {
	if r == nil {
		return ""
	}
	return r.TableID + "/" + r.ColumnID + "/" + r.NodeID
}
func sameColumn(a, b column) bool {
	ad, aerr := defaultSQL(a.Default)
	bd, berr := defaultSQL(b.Default)
	if aerr != nil || berr != nil {
		return false
	}
	return a.Type == b.Type && a.Nullable == b.Nullable && a.Primary == b.Primary && a.Unique == b.Unique && ad == bd && refIdentity(a.Ref) == refIdentity(b.Ref)
}
func sortedIndexes(t table) []index {
	out := slices.Clone(t.Indexes)
	slices.SortFunc(out, func(a, b index) int { return strings.Compare(a.ID, b.ID) })
	return out
}
func sameIndex(a, b index) bool {
	if a.ID != b.ID || a.Name != b.Name || a.Unique != b.Unique || len(a.Columns) != len(b.Columns) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i].ID != b.Columns[i].ID {
			return false
		}
	}
	return true
}

func columnDDL(c column, tables map[string]table) (string, error) {
	out := quote(c.Name) + " " + c.Type
	if c.Primary {
		out += " PRIMARY KEY"
	}
	if !c.Nullable {
		out += " NOT NULL"
	}
	if c.Unique {
		out += " UNIQUE"
	}
	d, err := defaultSQL(c.Default)
	if err != nil {
		return "", err
	}
	if d != "" {
		out += " DEFAULT " + d
	}
	if c.Ref != nil && c.Ref.TableID != "" {
		target, ok := tables[c.Ref.TableID]
		if !ok {
			return "", fmt.Errorf("column %s: referenced table ID %s is not desired", c.Name, c.Ref.TableID)
		}
		dest, ok := columnByID(target, c.Ref.ColumnID)
		if !ok {
			return "", fmt.Errorf("column %s: missing referenced column ID", c.Name)
		}
		out += " REFERENCES " + quote(target.Name) + " (" + quote(dest.Name) + ")"
	}
	// nodeId references target the identity adapter, not a sqlite.table resource.
	return out, nil
}
func createDDL(t table, name string, tables map[string]table) (string, error) {
	var cols []string
	for _, c := range t.Columns {
		s, err := columnDDL(c, tables)
		if err != nil {
			return "", err
		}
		cols = append(cols, s)
	}
	return "CREATE TABLE " + quote(name) + " (" + strings.Join(cols, ", ") + ")", nil
}
func createIndex(r resource, idx index) string {
	var cols []string
	for _, c := range idx.Columns {
		col, _ := columnByID(r.table, c.ID)
		cols = append(cols, quote(col.Name))
	}
	unique := ""
	if idx.Unique {
		unique = "UNIQUE "
	}
	return "CREATE " + unique + "INDEX " + quote(indexName(r.Key, idx.ID)) + " ON " + quote(r.table.Name) + " (" + strings.Join(cols, ", ") + ")"
}
func saveSQL(r resource) string {
	return "INSERT INTO " + quote(metadata) + " (resource_key,table_id,table_name,owner,spec_hash,spec_json) VALUES (" + strings.Join([]string{literal(r.Key), literal(r.table.ID), literal(r.table.Name), literal(r.Owner), literal(specHash(r.Spec)), literal(string(r.Spec))}, ",") + ") ON CONFLICT(resource_key) DO UPDATE SET table_id=excluded.table_id,table_name=excluded.table_name,owner=excluded.owner,spec_hash=excluded.spec_hash,spec_json=excluded.spec_json"
}
