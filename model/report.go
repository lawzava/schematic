package model

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"time"
)

// Read-only access for `schematic report` (M5.7, docs/prototype-plan.md
// section 2): counts the op log and the generations of a data directory while
// the server may be running. Nothing here writes, migrates or leaves the
// machine.

// OpenReadOnly opens an existing model database for reading only. It runs no
// migrations, and SQLite refuses every write: the file is opened with mode=ro
// and each connection is query_only. A missing file is an error wrapping
// os.ErrNotExist; nothing is created. In WAL mode a writer never blocks it, so
// it works while a server holds the database open.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("model: open %s: %w", path, err)
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	dsn := (&url.URL{Scheme: "file", Opaque: path, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("model: open %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("model: open %s: %w", path, err)
	}
	s := &Store{db: db, clock: time.Now, validator: NopValidator{}}
	s.ids = func() (string, error) { return "", fmt.Errorf("%w: the store is read-only", ErrInvalid) }
	return s, nil
}

// OpActivity is the op log of one actor type and session: how many ops and
// changes it wrote, and when its first and last op were recorded. It carries
// no actor ID, project, payload or idempotency key.
type OpActivity struct {
	ActorType ActorType
	Session   string
	Ops       int64
	Changes   int64
	First     string // created_at of the earliest op
	Last      string // created_at of the latest op
}

// OpActivity groups every project's ops recorded at or after since (an
// RFC 3339 prefix such as "2026-11-01"; empty means all) by actor type and
// session, ordered by both.
func (s *Store) OpActivity(ctx context.Context, since string) ([]OpActivity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT actor_type, COALESCE(session_id, ''), count(*), count(DISTINCT change_id),
		min(created_at), max(created_at)
		FROM op WHERE created_at >= ? GROUP BY actor_type, COALESCE(session_id, '') ORDER BY 1, 2`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OpActivity{}
	for rows.Next() {
		var a OpActivity
		var at string
		if err := rows.Scan(&at, &a.Session, &a.Ops, &a.Changes, &a.First, &a.Last); err != nil {
			return nil, err
		}
		a.ActorType = ActorType(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ActivityDays lists the distinct UTC dates (YYYY-MM-DD) on which ops were
// recorded at or after since, oldest first.
func (s *Store) ActivityDays(ctx context.Context, since string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT substr(created_at, 1, 10) FROM op WHERE created_at >= ? ORDER BY 1`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GenerationsSince returns the generations of every project and environment
// created at or after since (empty means all), without their models, ordered
// by project, environment and sequence.
func (s *Store) GenerationsSince(ctx context.Context, since string) ([]Generation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+generationCols+` FROM generation WHERE created_at >= ? ORDER BY project_id, env, seq`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Generation{}
	for rows.Next() {
		g, err := scanGeneration(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
