// Package model is the platform's durable model store: nodes, edges,
// operations, revisions, field provenance, intent, notes and pen ink, kept
// in SQLite (docs/block-catalog-and-model.md sections 5, 6, 7 and 10).
//
// All writes go through Store.Apply as typed operations in an atomic change.
// The package knows nothing about the UI, the HTTP API, the LLM, the compiler
// or the reconciler. Kind schemas live elsewhere; the store only calls the
// Validator it was given.
package model

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sync"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // pure Go SQLite driver, registered as "sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store is the model database. It is safe for concurrent use; writes are
// serialized.
type Store struct {
	db        *sql.DB
	clock     func() time.Time
	ids       func() (string, error)
	validator Validator
	sealer    Sealer

	writeMu sync.Mutex
}

// Option configures Open.
type Option func(*Store)

// WithClock sets the clock used for created_at columns. The default is
// time.Now.
func WithClock(clock func() time.Time) Option {
	return func(s *Store) { s.clock = clock }
}

// WithIDFunc replaces the ULID generator, for deterministic tests.
func WithIDFunc(next func() string) Option {
	return func(s *Store) { s.ids = func() (string, error) { return next(), nil } }
}

// WithValidator sets the kind registry seam. The default accepts any JSON
// object (see Validator).
func WithValidator(v Validator) Option {
	return func(s *Store) { s.validator = v }
}

// Open opens or creates the database file at path and migrates it to the
// current schema.
func Open(path string, opts ...Option) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Set("_txlock", "immediate")
	dsn := (&url.URL{Scheme: "file", Opaque: path, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("model: open %s: %w", path, err)
	}
	s := &Store{db: db, clock: time.Now, validator: NopValidator{}}
	gen := newULIDGen()
	s.ids = func() (string, error) { return gen.next(s.clock()) }
	for _, o := range opts {
		o(s)
	}
	if err := migrate(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// NewID returns a new ULID. Callers use it to name nodes and edges in a
// change that refers to them before they exist.
func (s *Store) NewID() (string, error) { return s.ids() }

func migrate(ctx context.Context, db *sql.DB) error {
	sub, err := fs.Sub(migrationFS, "migrations")
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub, goose.WithGoMigrations(placementMigration, idProvenanceMigration))
	if err != nil {
		return fmt.Errorf("model: migrations: %w", err)
	}
	if _, err := p.Up(ctx); err != nil && !errors.Is(err, goose.ErrNoNextVersion) {
		return fmt.Errorf("model: migrate: %w", err)
	}
	return nil
}

func (s *Store) now() string { return s.clock().UTC().Format(time.RFC3339Nano) }
