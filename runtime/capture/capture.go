// Package capture is the inbox of what an environment would have sent to the
// outside world (decision #17): email that draft never delivers and outbound
// HTTP requests that draft records instead of sending. One SQLite file per
// environment (decision #32) holds the items. The inbox is bounded by count
// and bytes, oldest first out, and never leaves the machine: nothing in this
// package opens a network connection.
//
// runtime/egress is the only writer; the API and the canvas read. The package
// never imports model, llm or the logic executor.
package capture

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Item kinds.
const (
	KindEmail   = "email"
	KindRequest = "request"
)

// Outcomes of a recorded request.
const (
	// OutcomeCaptured: draft recorded the request and did not send it.
	OutcomeCaptured = "captured"
	// OutcomePassed: the host is on the draft allowlist; the request was sent
	// and its status is recorded.
	OutcomePassed = "passed"
	// OutcomeFailed: the request was sent and failed before an answer.
	OutcomeFailed = "failed"
)

// Defaults for the Limits fields.
const (
	DefaultMaxItems     = 500
	DefaultMaxBytes     = 32 << 20
	DefaultMaxItemBytes = 2 << 20
	DefaultPageSize     = 50
	MaxPageSize         = 200
)

// Limits bound one inbox. Zero values take the defaults.
type Limits struct {
	// MaxItems caps the stored items; the oldest are dropped.
	MaxItems int
	// MaxBytes caps the stored item bytes (the encoded items); the oldest are
	// dropped.
	MaxBytes int64
	// MaxItemBytes caps one item. A larger item is refused with ErrTooLarge.
	MaxItemBytes int
}

func (l Limits) withDefaults() Limits {
	if l.MaxItems <= 0 {
		l.MaxItems = DefaultMaxItems
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultMaxBytes
	}
	if l.MaxItemBytes <= 0 {
		l.MaxItemBytes = DefaultMaxItemBytes
	}
	if int64(l.MaxItemBytes) > l.MaxBytes {
		l.MaxItemBytes = int(l.MaxBytes)
	}
	return l
}

// Errors.
var (
	ErrNotFound = errors.New("capture: no such item")
	ErrTooLarge = errors.New("capture: the item is too large to store")
)

// Email is a captured message. Text and HTML are the parts as the sender gave
// them, cut at the sender-side cap (Truncated says so).
type Email struct {
	From      string              `json:"from"`
	To        []string            `json:"to"`
	Cc        []string            `json:"cc,omitempty"`
	Bcc       []string            `json:"bcc,omitempty"`
	ReplyTo   string              `json:"replyTo,omitempty"`
	Subject   string              `json:"subject"`
	Text      string              `json:"text,omitempty"`
	HTML      string              `json:"html,omitempty"`
	Headers   map[string][]string `json:"headers,omitempty"`
	Truncated bool                `json:"truncated,omitempty"`
}

// Request is a recorded outbound HTTP request. The URL has no credentials and
// no secret query values, and secret headers hold "[redacted]".
type Request struct {
	Method    string              `json:"method"`
	URL       string              `json:"url"`
	Headers   map[string][]string `json:"headers,omitempty"`
	Body      string              `json:"body,omitempty"`
	BodySize  int                 `json:"bodySize"`
	Truncated bool                `json:"truncated,omitempty"`
	// Note says why Body is empty when the body could not be redacted.
	Note    string `json:"note,omitempty"`
	Outcome string `json:"outcome"`
	// Status is the answer's status of a passed request.
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Item is one inbox entry. List returns summaries (no Email or Request); Get
// returns the whole item.
type Item struct {
	ID     int64     `json:"id"`
	Kind   string    `json:"kind"`
	At     time.Time `json:"at"`
	Source string    `json:"source,omitempty"`
	// Title is the subject of an email, or "METHOD URL" of a request.
	Title   string   `json:"title"`
	Size    int      `json:"size"`
	Email   *Email   `json:"email,omitempty"`
	Request *Request `json:"request,omitempty"`
}

// Query selects a page of summaries, newest first.
type Query struct {
	// Kind limits the page to emails or requests; empty lists both.
	Kind string
	// Before lists items with an ID below it (the previous page's Next).
	Before int64
	// Limit is the page size (default DefaultPageSize, at most MaxPageSize).
	Limit int
}

// Page is a page of summaries. Next is the Before of the following page, or
// zero on the last page.
type Page struct {
	Items []Item `json:"items"`
	Next  int64  `json:"next,omitempty"`
}

var envName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Store is the inbox of one environment.
type Store struct {
	env string
	lim Limits
	mu  sync.Mutex // serializes writers so pruning sees a consistent total
	db  *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS captures (
  id     INTEGER PRIMARY KEY AUTOINCREMENT,
  kind   TEXT NOT NULL,
  at     INTEGER NOT NULL,
  source TEXT NOT NULL,
  title  TEXT NOT NULL,
  size   INTEGER NOT NULL,
  data   BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS captures_kind ON captures(kind, id);
PRAGMA user_version = 1;
`

// Open opens, creating when needed, the inbox of env under dir:
// <dir>/<env>.sqlite, private to the binary's user.
func Open(dir, env string, lim Limits) (*Store, error) {
	if !envName.MatchString(env) {
		return nil, fmt.Errorf("capture: %q is not an environment name", env)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, env+".sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		db.Close()
		return nil, err
	}
	if version > 1 {
		db.Close()
		return nil, fmt.Errorf("capture: %s has schema version %d, newer than this binary", filepath.Base(path), version)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{env: env, lim: lim.withDefaults(), db: db}, nil
}

// Env is the environment this inbox belongs to.
func (s *Store) Env() string { return s.env }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Add stores an item and returns its ID, then drops the oldest items until the
// inbox is within its limits. Item.ID and Item.Size are ignored.
func (s *Store) Add(ctx context.Context, it Item) (int64, error) {
	if it.Kind != KindEmail && it.Kind != KindRequest {
		return 0, fmt.Errorf("capture: unknown kind %q", it.Kind)
	}
	if (it.Kind == KindEmail) != (it.Email != nil) || (it.Kind == KindRequest) != (it.Request != nil) {
		return 0, errors.New("capture: the item does not carry the body of its kind")
	}
	data, err := json.Marshal(struct {
		Email   *Email   `json:"email,omitempty"`
		Request *Request `json:"request,omitempty"`
	}{it.Email, it.Request})
	if err != nil {
		return 0, err
	}
	if len(data) > s.lim.MaxItemBytes {
		return 0, ErrTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO captures(kind, at, source, title, size, data) VALUES(?,?,?,?,?,?)`,
		it.Kind, it.At.UnixMilli(), it.Source, it.Title, len(data), data)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	// Oldest out: by count, then by the running total of bytes from the newest.
	if _, err := tx.ExecContext(ctx, `DELETE FROM captures WHERE id <= (SELECT id FROM captures ORDER BY id DESC LIMIT 1 OFFSET ?)`, s.lim.MaxItems); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM captures WHERE id IN (SELECT id FROM (SELECT id, SUM(size) OVER (ORDER BY id DESC) AS run FROM captures) WHERE run > ?)`, s.lim.MaxBytes); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// List returns a page of summaries, newest first.
func (s *Store) List(ctx context.Context, q Query) (Page, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)
	query := `SELECT id, kind, at, source, title, size FROM captures WHERE (? = '' OR kind = ?) AND (? <= 0 OR id < ?) ORDER BY id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, q.Kind, q.Kind, q.Before, q.Before, limit+1)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page := Page{Items: []Item{}}
	for rows.Next() {
		var it Item
		var at int64
		if err := rows.Scan(&it.ID, &it.Kind, &at, &it.Source, &it.Title, &it.Size); err != nil {
			return Page{}, err
		}
		it.At = time.UnixMilli(at).UTC()
		page.Items = append(page.Items, it)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = page.Items[limit-1].ID
	}
	return page, nil
}

// Get returns one whole item.
func (s *Store) Get(ctx context.Context, id int64) (Item, error) {
	var it Item
	var at int64
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT id, kind, at, source, title, size, data FROM captures WHERE id = ?`, id).
		Scan(&it.ID, &it.Kind, &at, &it.Source, &it.Title, &it.Size, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, err
	}
	it.At = time.UnixMilli(at).UTC()
	var body struct {
		Email   *Email   `json:"email"`
		Request *Request `json:"request"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return Item{}, fmt.Errorf("capture: item %d is unreadable: %w", id, err)
	}
	it.Email, it.Request = body.Email, body.Request
	return it, nil
}

// Stats returns the number of stored items and their bytes.
func (s *Store) Stats(ctx context.Context) (items int, bytes int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM captures`).Scan(&items, &bytes)
	return
}
