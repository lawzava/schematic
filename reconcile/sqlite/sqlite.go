// Package sqlite reconciles application data in one pure-Go SQLite database per
// environment. The data directory belongs to one project; it is not a model DB.
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
	_ "modernc.org/sqlite"
)

// Adapter opens connections per operation. A plan contains executable SQL and
// is trusted application input, never a request-body SQL execution interface.
type Adapter struct {
	dataDir string
	mu      sync.Mutex
}

var _ reconcile.Adapter = (*Adapter)(nil)

func New(dataDir string) (*Adapter, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("SQLite app-data directory is required")
	}
	path, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	return &Adapter{dataDir: path}, nil
}
func (a *Adapter) Kinds() []string { return []string{kind} }

// DBPath also lets the application data API open the same environment file.
func (a *Adapter) DBPath(env string) (string, error) {
	if env != "draft" && env != "prod" {
		return "", fmt.Errorf("environment must be draft or prod")
	}
	return filepath.Join(a.dataDir, env+".sqlite"), nil
}
func (a *Adapter) open(ctx context.Context, env string) (*sql.DB, error) {
	return a.openDB(ctx, env, false)
}

func (a *Adapter) openDB(ctx context.Context, env string, immediate bool) (*sql.DB, error) {
	path, err := a.DBPath(env)
	if err != nil {
		return nil, err
	}
	// Pre-create with private permissions, rather than SQLite's umask default.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	if immediate {
		// Wait for writers before reading the guard, not on a lock upgrade.
		path += "?_txlock=immediate"
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

const createMetadata = `CREATE TABLE IF NOT EXISTS "_schematic_owned" (
 resource_key TEXT PRIMARY KEY,
 table_id TEXT NOT NULL UNIQUE,
 table_name TEXT NOT NULL UNIQUE,
 owner TEXT NOT NULL,
 spec_hash TEXT NOT NULL,
 spec_json TEXT NOT NULL
)`

func (a *Adapter) Observe(ctx context.Context, env string) ([]compile.Resource, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	db, err := a.open(ctx, env)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s, err := observe(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := make([]compile.Resource, 0, len(s.owned))
	for _, r := range s.ordered() {
		if s.tables[r.table.Name] {
			out = append(out, r.Resource)
		}
	}
	return out, nil
}

// Preflight catches changes during the snapshot before other adapters apply.
func (a *Adapter) Preflight(ctx context.Context, env string, p reconcile.Plan) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	db, err := a.open(ctx, env)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return checkGuard(ctx, tx, p)
}

func checkGuard(ctx context.Context, tx *sql.Tx, p reconcile.Plan) error {
	schema, err := schemaGuard(ctx, tx)
	if err != nil {
		return err
	}
	if schema != p.Guard {
		return fmt.Errorf("%w: SQLite schema or ownership changed", reconcile.ErrStalePlan)
	}
	for _, step := range p.Steps {
		if step.Safety != reconcile.Destructive {
			continue
		}
		var c tableCount
		if json.Unmarshal([]byte(step.Guard), &c) != nil {
			return fmt.Errorf("%w: missing SQLite row count guard", reconcile.ErrStalePlan)
		}
		if c.Name == "" {
			continue // ownership only; the table was already absent
		}
		n, err := rowCount(ctx, tx, c.Name)
		if err != nil {
			return err
		}
		if n != c.Rows {
			return fmt.Errorf("%w: row count changed for table %s", reconcile.ErrStalePlan, c.Name)
		}
	}
	return nil
}

// Apply executes every step and ownership update atomically. Foreign keys must
// be disabled before BEGIN for SQLite's create-copy-drop-rename rebuild recipe;
// foreign_key_check validates the complete result before COMMIT. No cascades run
// while the old table is dropped, so referencing rows survive a rebuild.
func (a *Adapter) Apply(ctx context.Context, env string, p reconcile.Plan, confirmDestructive bool) error {
	if p.Env != env {
		return fmt.Errorf("plan environment %q does not match %q", p.Env, env)
	}
	if p.Guard == "" {
		return fmt.Errorf("missing SQLite plan guard")
	}
	if p.Destructive() && !confirmDestructive {
		return fmt.Errorf("destructive SQLite plan requires explicit confirmation")
	}
	for _, s := range p.Steps {
		if s.Safety < reconcile.Safe || s.Safety > reconcile.Destructive {
			return fmt.Errorf("invalid step safety")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	db, err := a.openDB(ctx, env, true)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkGuard(ctx, tx, p); err != nil {
		return err
	}
	if len(p.Steps) > 0 {
		if _, err = tx.ExecContext(ctx, createMetadata); err != nil {
			return err
		}
	}
	for _, s := range p.Steps {
		for _, statement := range s.SQL {
			if _, err = tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("%s %s: %w", s.Key, s.Action, err)
			}
		}
	}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("foreign key check: %w", err)
	}
	broken := rows.Next()
	rowErr := rows.Err()
	closeErr := rows.Close()
	if rowErr != nil {
		return rowErr
	}
	if closeErr != nil {
		return closeErr
	}
	if broken {
		return fmt.Errorf("plan would violate foreign keys; transaction rolled back")
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return nil
}
