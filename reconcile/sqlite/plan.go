package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Plan observes a consistent snapshot. Only sqlite.table resources belong in
// desired; filtering a complete graph is the caller's dispatch responsibility.
func (a *Adapter) Plan(ctx context.Context, env string, desired []compile.Resource) (reconcile.Plan, error) {
	p := reconcile.Plan{Env: env, Steps: []reconcile.Step{}}
	a.mu.Lock()
	defer a.mu.Unlock()
	db, err := a.open(ctx, env)
	if err != nil {
		return p, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	s, err := observe(ctx, tx)
	if err != nil {
		return p, err
	}
	// A table the adapter refuses fails its block only: Plan returns
	// reconcile.ResourceErrors with the plan of every other block (issue
	// #126). The refused block plans nothing, so it keeps every table it
	// has, as it is, with its rows; its other tables wait with it, so a block
	// never applies half of its tables. Column refs stay within one block
	// (kinds resolveRef), so no other block's DDL depends on it. One message
	// per block: the loop shows it on the block.
	failed := reconcile.ResourceErrors{}
	failedKey := map[string]string{} // owner to the key that carries its message
	ownerOf := map[string]string{}
	refuse := func(key string, err error) {
		owner := ownerOf[key]
		k, ok := failedKey[owner]
		if !ok {
			failedKey[owner], failed[key] = key, err
			return
		}
		if !strings.Contains(failed[k].Error(), err.Error()) {
			failed[k] = errors.New(failed[k].Error() + " " + err.Error())
		}
	}
	active := func(key string) bool {
		_, refused := failedKey[ownerOf[key]]
		return !refused
	}
	want := map[string]resource{}
	// identities are the name and stable ID of every desired table that has
	// them, read before anything else is validated: a table refused for its
	// details (a stored default that is no literal) still claims its name
	// and ID, so a clash with it fails both blocks (review F2).
	type identity struct{ key, id, name string }
	var identities []identity
	for _, r := range desired {
		if _, ok := ownerOf[r.Key]; ok {
			return p, fmt.Errorf("duplicate resource key %s", r.Key)
		}
		ownerOf[r.Key] = r.Owner
		var id struct{ ID, Name string }
		if json.Unmarshal(r.Spec, &id) == nil {
			identities = append(identities, identity{r.Key, id.ID, id.Name})
		}
		parsed, err := parseSpec(r)
		if err != nil {
			refuse(r.Key, err)
			continue
		}
		want[r.Key] = parsed
	}
	keys := make([]string, 0, len(want))
	for key := range want {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	// Every block's tables share one database: a name (as SQLite folds it)
	// or a stable ID that two blocks use fails both blocks.
	slices.SortFunc(identities, func(a, b identity) int { return strings.Compare(a.key, b.key) })
	byID, byName := map[string]int{}, map[string]int{}
	for _, t := range identities {
		if t.id != "" {
			byID[t.id]++
		}
		if t.name != "" {
			byName[foldName(t.name)]++
		}
	}
	for _, t := range identities {
		if byID[t.id] > 1 {
			refuse(t.key, fmt.Errorf("Table ID %q is used by more than one data block. Table IDs are shared by all data blocks of a project: give the table another ID.", t.id))
		}
		if byName[foldName(t.name)] > 1 {
			refuse(t.key, fmt.Errorf("Table name %q is used by more than one data block. Table names are shared by all data blocks of a project: rename the table in one of them.", t.name))
		}
	}
	tables := map[string]table{}
	for _, key := range keys {
		tables[want[key].table.ID] = want[key].table
	}
	// Validate every reference even when a table would otherwise be unchanged.
	for _, key := range keys {
		if _, err := createDDL(want[key].table, want[key].table.Name, tables); err != nil && active(key) {
			refuse(key, err)
		}
	}
	for _, key := range keys {
		if !active(key) {
			continue
		}
		r := want[key]
		old, exists := s.owned[key]
		if exists && old.table.ID != r.table.ID {
			refuse(key, fmt.Errorf("the stable ID of table %s changed", r.table.Name))
			continue
		}
		for tableName := range s.tables {
			if foldName(tableName) == foldName(r.table.Name) && (!exists || foldName(tableName) != foldName(old.table.Name)) {
				refuse(key, fmt.Errorf("table name %s is already occupied; refusing adoption or rename collision", r.table.Name))
			}
		}
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { return !active(key) })
	// SQLite rewrites foreign keys during renames. Finish every existing
	// object's renames before any new/rebuilt table installs references using
	// the final desired names, including graphs with cyclic references.
	renamed := map[string]bool{}
	for _, key := range keys {
		r := want[key]
		old, exists := s.owned[key]
		if !exists || !s.tables[old.table.Name] {
			continue
		}
		// INTEGER PRIMARY KEY maps NULL to a fresh rowid, even with NOT NULL.
		// Check physical column names before preparing any stable-ID renames.
		for _, c := range r.table.Columns {
			prev, ok := columnByID(old.table, c.ID)
			if !ok || !c.Primary || c.Type != "INTEGER" || prev.Primary && prev.Type == "INTEGER" {
				continue
			}
			var hasNull bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+quote(old.table.Name)+" WHERE "+quote(prev.Name)+" IS NULL)").Scan(&hasNull); err != nil {
				return p, err
			}
			if hasNull {
				refuse(key, fmt.Errorf("table %s: cannot make column %s an INTEGER PRIMARY KEY: NULL values would become new rowids", r.table.Name, c.Name))
			}
		}
		if !active(key) {
			continue
		}
		prepared, steps := prepareRenames(old, r)
		if len(steps) > 0 {
			delete(s.tables, old.table.Name)
			s.tables[prepared.table.Name] = true
			s.unmanaged[prepared.table.Name] = s.unmanaged[old.table.Name]
			s.owned[key] = prepared
			p.Steps = append(p.Steps, steps...)
			renamed[key] = true
		}
	}
	for _, key := range keys {
		r := want[key]
		old, exists := s.owned[key]
		if !exists || !s.tables[old.table.Name] {
			ddl, err := createDDL(r.table, r.table.Name, tables)
			if err != nil {
				return p, err
			}
			sql := []string{ddl}
			for _, idx := range sortedIndexes(r.table) {
				sql = append(sql, createIndex(r, idx))
			}
			p.Steps = append(p.Steps, step(r, "create_table", reconcile.Safe, "Create application table", sql...))
			continue
		}
		steps, err := diffTable(ctx, tx, old, r, tables, s)
		var refused refusal
		if errors.As(err, &refused) {
			refuse(key, err)
			continue
		}
		if err != nil {
			return p, err
		}
		if len(steps) == 0 && !renamed[key] && s.savedHash[key] != specHash(r.Spec) {
			steps = append(steps, step(r, "update_metadata", reconcile.Safe, "Update resource ownership spec"))
		}
		p.Steps = append(p.Steps, steps...)
	}
	for _, old := range s.ordered() {
		if _, refused := failedKey[old.Owner]; refused {
			continue // a refused block keeps every table it has
		}
		if _, ok := want[old.Key]; !ok {
			var sql []string
			if s.tables[old.table.Name] {
				sql = append(sql, "DROP TABLE "+quote(old.table.Name))
			}
			sql = append(sql, "DELETE FROM "+quote(metadata)+" WHERE resource_key="+literal(old.Key))
			p.Steps = append(p.Steps, reconcile.Step{Key: old.Key, Action: "drop_table", Safety: reconcile.Destructive, Detail: "Remove owned application table", SQL: sql})
		}
	}
	// Steps planned for a block before one of its tables was refused wait
	// with the block.
	p.Steps = slices.DeleteFunc(p.Steps, func(st reconcile.Step) bool {
		o, desired := ownerOf[st.Key]
		_, refused := failedKey[o]
		return desired && refused
	})
	p.Guard, err = planGuard(ctx, tx, s, p.Steps)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if len(failed) > 0 {
		return p, failed
	}
	return p, nil
}

// refusal is a table the plan refuses for what the model asks of it, in
// words for the person: its block fails, every other block plans.
type refusal struct{ error }

type tableCount struct {
	Name string
	Rows int64
}

// Schema and ownership guard the whole plan. Row counts belong to destructive
// steps so filtering a step also removes its count from the approval.
func planGuard(ctx context.Context, tx *sql.Tx, s state, steps []reconcile.Step) (string, error) {
	for i, step := range steps {
		if step.Action != "drop_table" && step.Action != "rebuild_table" {
			continue
		}
		// Renames are planned but not executed yet. A missing table only
		// needs its ownership entry removed; the schema guard covers that.
		var c tableCount
		if name := s.physicalName[step.Key]; s.schema[name] != "" {
			rows, err := rowCount(ctx, tx, name)
			if err != nil {
				return "", err
			}
			c = tableCount{Name: name, Rows: rows}
			steps[i].Description = describeTable(step, name, c.Rows)
		}
		if step.Safety == reconcile.Destructive {
			raw, err := json.Marshal(c)
			if err != nil {
				return "", err
			}
			steps[i].Guard = string(raw)
		}
	}
	return schemaGuard(ctx, tx)
}

func rowCount(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
	var n int64
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+quote(name)).Scan(&n)
	return n, err
}

// Hash schema and ownership separately so their boundaries are unambiguous.
func schemaGuard(ctx context.Context, tx *sql.Tx) (string, error) {
	schema := `SELECT coalesce(group_concat(v,''),'') FROM (SELECT quote(type)||quote(name)||quote(tbl_name)||quote(sql) AS v FROM sqlite_schema ORDER BY type,name)`
	queries := []string{schema}
	var hasMetadata bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)`, metadata).Scan(&hasMetadata); err != nil {
		return "", err
	}
	if hasMetadata {
		queries = append(queries, `SELECT coalesce(group_concat(v,''),'') FROM (SELECT quote(resource_key)||quote(table_id)||quote(table_name)||quote(owner)||quote(spec_hash)||quote(spec_json) AS v FROM _schematic_owned ORDER BY resource_key)`)
	}
	var fingerprint string
	for _, q := range queries {
		var snapshot string
		if err := tx.QueryRowContext(ctx, q).Scan(&snapshot); err != nil {
			return "", err
		}
		fingerprint += hash([]byte(snapshot))
	}
	return hash([]byte(fingerprint)), nil
}
func step(r resource, action string, safety reconcile.Safety, detail string, sql ...string) reconcile.Step {
	return reconcile.Step{Key: r.Key, Action: action, Safety: safety, Detail: detail, SQL: append(sql, saveSQL(r))}
}
func diffTable(ctx context.Context, tx *sql.Tx, old, want resource, tables map[string]table, s state) ([]reconcile.Step, error) {
	a, b := old.table, want.table
	rebuild := false
	safety := reconcile.Disruptive
	var removed bool
	for _, c := range a.Columns {
		if _, ok := columnByID(b, c.ID); !ok {
			rebuild = true
			safety = reconcile.Destructive
			removed = true
		}
	}
	var additions []column
	var required []string // added NOT NULL columns without a default
	for _, c := range b.Columns {
		prev, exists := columnByID(a, c.ID)
		if exists {
			if !sameColumn(prev, c) {
				rebuild = true
				if prev.Type != c.Type {
					safety = reconcile.Destructive
				}
			}
		} else {
			additions = append(additions, c)
			if c.Primary || c.Unique || c.Ref != nil {
				rebuild = true
			}
			d, _ := defaultSQL(c.Default)
			if !c.Nullable && (d == "" || strings.EqualFold(d, "NULL")) {
				var rows int
				if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+quote(s.physicalName[want.Key])+" LIMIT 1)").Scan(&rows); err != nil {
					return nil, err
				}
				if rows != 0 {
					// The draft loop plans after every edit, so this is the
					// edit-time refusal; promote plans prod the same way.
					return nil, refusal{fmt.Errorf("table %s has rows, so the new column %s needs a default; set Default or turn on Nullable", a.Name, c.Name)}
				}
				required = append(required, c.Name)
				rebuild = true // SQLite ADD COLUMN rejects this even on some empty schemas.
			}
		}
	}
	// SQLite appends columns. Rebuild if the requested SELECT * order differs.
	var expected []string
	for _, c := range a.Columns {
		if _, ok := columnByID(b, c.ID); ok {
			expected = append(expected, c.ID)
		}
	}
	for _, c := range additions {
		expected = append(expected, c.ID)
	}
	var actual []string
	for _, c := range b.Columns {
		actual = append(actual, c.ID)
	}
	if !slices.Equal(expected, actual) {
		rebuild = true
	}
	if rebuild {
		if object := s.unmanaged[a.Name]; object != "" {
			return nil, refusal{fmt.Errorf("table %s: rebuild is blocked by unmanaged %s; resolve schema drift first", a.Name, object)}
		}
		sql, err := rebuildSQL(old, want, tables)
		if err != nil {
			return nil, err
		}
		detail := "Rebuild table preserving rows by stable column ID"
		if removed {
			detail += "; removed column data is discarded"
		}
		// Describe reads the names after this marker, so it comes last.
		switch len(required) {
		case 0:
		case 1:
			detail += requiredMarker + "column " + required[0]
		default:
			detail += requiredMarker + "columns " + strings.Join(required, ", ")
		}
		return []reconcile.Step{step(want, "rebuild_table", safety, detail, sql...)}, nil
	}
	var steps []reconcile.Step
	for _, c := range additions {
		ddl, err := columnDDL(c, tables)
		if err != nil {
			return nil, err
		}
		steps = append(steps, step(want, "add_column", reconcile.Safe, "Add column "+c.Name, "ALTER TABLE "+quote(b.Name)+" ADD COLUMN "+ddl))
	}
	for _, idx := range sortedIndexes(a) {
		same := false
		for _, next := range b.Indexes {
			if sameIndex(idx, next) {
				same = true
			}
		}
		if !same {
			steps = append(steps, step(want, "drop_index", reconcile.Safe, "Drop owned index", "DROP INDEX "+quote(indexName(want.Key, idx.ID))))
		}
	}
	for _, idx := range sortedIndexes(b) {
		same := false
		for _, prev := range a.Indexes {
			if sameIndex(prev, idx) {
				same = true
			}
		}
		if !same {
			steps = append(steps, step(want, "create_index", reconcile.Safe, "Create index", createIndex(want, idx)))
		}
	}
	return steps, nil
}

func renameTableSQL(key, from, to string) []string {
	if strings.EqualFold(from, to) {
		// SQLite rejects a direct table rename that changes only letter case.
		temp := "_schematic_rename_" + hash([]byte(key))[:24]
		return []string{"ALTER TABLE " + quote(from) + " RENAME TO " + quote(temp), "ALTER TABLE " + quote(temp) + " RENAME TO " + quote(to)}
	}
	return []string{"ALTER TABLE " + quote(from) + " RENAME TO " + quote(to)}
}

func prepareRenames(old, want resource) (resource, []reconcile.Step) {
	old.table.Columns = slices.Clone(old.table.Columns)
	var steps []reconcile.Step
	if old.table.Name != want.table.Name {
		steps = append(steps, step(want, "rename_table", reconcile.Safe, "Rename table by stable ID", renameTableSQL(want.Key, old.table.Name, want.table.Name)...))
		old.table.Name = want.table.Name
	}
	collision := false
	for _, c := range want.table.Columns {
		if prev, ok := columnByID(old.table, c.ID); ok && prev.Name != c.Name {
			for _, other := range old.table.Columns {
				collision = collision || other.ID != c.ID && strings.EqualFold(other.Name, c.Name)
			}
		}
	}
	var sql []string
	for i, c := range old.table.Columns {
		dest, ok := columnByID(want.table, c.ID)
		if collision && (!ok || dest.Name != c.Name) {
			temp := "_schematic_rename_" + hash([]byte(c.ID))[:24]
			sql = append(sql, "ALTER TABLE "+quote(old.table.Name)+" RENAME COLUMN "+quote(c.Name)+" TO "+quote(temp))
			old.table.Columns[i].Name = temp
		}
	}
	for i, c := range old.table.Columns {
		if dest, ok := columnByID(want.table, c.ID); ok && dest.Name != c.Name {
			sql = append(sql, "ALTER TABLE "+quote(old.table.Name)+" RENAME COLUMN "+quote(c.Name)+" TO "+quote(dest.Name))
			old.table.Columns[i].Name = dest.Name
		}
	}
	if len(sql) > 0 {
		steps = append(steps, step(want, "rename_column", reconcile.Safe, "Rename columns by stable ID before installing final references", sql...))
	}
	return old, steps
}

func rebuildSQL(old, want resource, tables map[string]table) ([]string, error) {
	temp := "_schematic_rebuild_" + hash([]byte(want.Key))[:24]
	ddl, err := createDDL(want.table, temp, tables)
	if err != nil {
		return nil, err
	}
	sql := []string{ddl}
	var dest, source []string
	for _, c := range want.table.Columns {
		dest = append(dest, quote(c.Name))
		if prev, ok := columnByID(old.table, c.ID); ok {
			expr := quote(prev.Name)
			if prev.Type != c.Type {
				expr = "CAST(" + expr + " AS " + c.Type + ")"
			}
			source = append(source, expr)
		} else {
			d, _ := defaultSQL(c.Default)
			if d == "" {
				d = "NULL"
			}
			source = append(source, d)
		}
	}
	// Preserve implicit row identities too. An INTEGER PRIMARY KEY already
	// aliases rowid and is copied through its declared column.
	integerPK := false
	for _, c := range want.table.Columns {
		integerPK = integerPK || c.Primary && c.Type == "INTEGER"
	}
	if !integerPK {
		for _, alias := range []string{"rowid", "_rowid_", "oid"} {
			shadowed := false
			for _, t := range []table{old.table, want.table} {
				for _, c := range t.Columns {
					shadowed = shadowed || strings.EqualFold(c.Name, alias)
				}
			}
			if !shadowed {
				dest = append(dest, quote(alias))
				source = append(source, quote(alias))
				break
			}
		}
	}
	sql = append(sql, "INSERT INTO "+quote(temp)+" ("+strings.Join(dest, ", ")+") SELECT "+strings.Join(source, ", ")+" FROM "+quote(old.table.Name), "DROP TABLE "+quote(old.table.Name), "ALTER TABLE "+quote(temp)+" RENAME TO "+quote(want.table.Name))
	for _, idx := range sortedIndexes(want.table) {
		sql = append(sql, createIndex(want, idx))
	}
	return sql, nil
}
