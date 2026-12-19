package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// schema is version 2 of a users database (version 1 had no sessions.consumer;
// openStore upgrades it, and its sessions, which have no consumer, never match
// again). Passwords are argon2id PHC strings; session tokens are stored as a
// SHA-256 hex digest, never as issued. A session belongs to the consumer (the
// frontend block) that issued it.
const schema = `
CREATE TABLE IF NOT EXISTS users (
  id            TEXT PRIMARY KEY,
  email         TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  roles         TEXT NOT NULL DEFAULT '[]',
  created_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
  token_hash   TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  consumer     TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires_at);
PRAGMA user_version = 2;
`

var errExists = errors.New("auth: email already registered")

// store is one users block's database for one environment.
type store struct {
	db *sql.DB
}

type userRow struct {
	ID    string
	Email string
	Hash  string
	Roles []string
}

type sessionRow struct {
	user                         userRow
	consumer                     string
	createdAt, lastSeen, expires int64
}

// openStore opens, creating when needed, the database at path. The file is
// private to the binary's user.
func openStore(path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := migrate(db, filepath.Base(path)); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db: db}, nil
}

// migrate brings the file to the current schema in one write transaction.
// BEGIN IMMEDIATE serializes concurrent openers (other processes included),
// and SQLite DDL and user_version are transactional, so a crash leaves the
// file either untouched or fully upgraded. The column check also repairs a
// file left half-upgraded by an earlier binary.
func migrate(db *sql.DB, name string) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	var version int
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > 2 {
		return fmt.Errorf("auth: %s has schema version %d, newer than this binary", name, version)
	}
	if version == 1 {
		var has int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name = 'consumer'`).Scan(&has); err != nil {
			return err
		}
		if has == 0 {
			if _, err := conn.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN consumer TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

func (s *store) close() error { return s.db.Close() }

func parseRoles(raw string) []string {
	var roles []string
	if json.Unmarshal([]byte(raw), &roles) != nil {
		return nil
	}
	return roles
}

func encodeRoles(roles []string) string {
	if roles == nil {
		roles = []string{}
	}
	b, _ := json.Marshal(roles)
	return string(b)
}

func (s *store) createUser(ctx context.Context, u userRow, now int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (id, email, password_hash, roles, created_at) VALUES (?, ?, ?, ?, ?)`,
		u.ID, u.Email, u.Hash, encodeRoles(u.Roles), now)
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return errExists
	}
	return err
}

func (s *store) userByEmail(ctx context.Context, email string) (userRow, error) {
	var u userRow
	var roles string
	err := s.db.QueryRowContext(ctx, `SELECT id, email, password_hash, roles FROM users WHERE email = ?`, email).Scan(&u.ID, &u.Email, &u.Hash, &roles)
	u.Roles = parseRoles(roles)
	return u, err
}

func (s *store) setRoles(ctx context.Context, id string, roles []string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET roles = ? WHERE id = ?`, encodeRoles(roles), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *store) createSession(ctx context.Context, tokenHash, userID, consumer string, now, expires int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, consumer, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		tokenHash, userID, consumer, now, now, expires)
	return err
}

func (s *store) session(ctx context.Context, tokenHash string) (sessionRow, error) {
	var r sessionRow
	var roles string
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.email, u.roles, s.consumer, s.created_at, s.last_seen_at, s.expires_at
FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, tokenHash).
		Scan(&r.user.ID, &r.user.Email, &roles, &r.consumer, &r.createdAt, &r.lastSeen, &r.expires)
	r.user.Roles = parseRoles(roles)
	return r, err
}

func (s *store) touchSession(ctx context.Context, tokenHash string, now int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?`, now, tokenHash)
	return err
}

// deleteSession revokes a session, but only through the consumer that issued it.
func (s *store) deleteSession(ctx context.Context, tokenHash, consumer string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ? AND consumer = ?`, tokenHash, consumer)
	return err
}

// sweep deletes sessions that are past their absolute expiry or idle for
// longer than idleSeconds.
func (s *store) sweep(ctx context.Context, now, idleSeconds int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?`, now, now-idleSeconds)
	return err
}
