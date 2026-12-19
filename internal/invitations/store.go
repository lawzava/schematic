package invitations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type Service struct {
	db            *sql.DB
	client        *http.Client
	keys          map[string]string
	now           func() time.Time
	probes, joins chan struct{}
	mu            sync.Mutex
	window        time.Time
	attempts      map[string]int
}

func (p Pool) Open(root string) (*Service, error) {
	dir, err := filepath.Abs(filepath.Join(root, "builder-access"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "invitations.sqlite")}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	// One writer. A reservation commits before the first mutating RPC. Never
	// release an origin, including after retirement, timeout or restart.
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS links(
 id TEXT PRIMARY KEY, digest BLOB UNIQUE NOT NULL, label TEXT NOT NULL,
 max_uses INTEGER NOT NULL, expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS members(
 id TEXT PRIMARY KEY, link TEXT NOT NULL REFERENCES links(id), browser BLOB NOT NULL,
 name TEXT NOT NULL, origin TEXT NOT NULL UNIQUE, assignment TEXT NOT NULL UNIQUE,
 UNIQUE(link,browser))`)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Service{
		db: db, keys: map[string]string{}, client: controlClient(), now: time.Now,
		probes: make(chan struct{}, 16), joins: make(chan struct{}, 16),
	}
	for _, slot := range p {
		s.keys[slot.Origin] = slot.Token
	}
	return s, nil
}

func (s *Service) Close() error {
	s.client.CloseIdleConnections()
	return s.db.Close()
}

type claim struct {
	token, browser [32]byte
	name           string
}
type reservation struct {
	origin, assignment string
	fresh              bool
}

// Check the link before probing and again inside the reservation transaction.
// A concurrent retry may have won the same browser claim during a probe.
func (s *Service) reserve(ctx context.Context, c claim, origin string) (reservation, string) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return reservation{}, unavailable
	}
	defer tx.Rollback()
	var id string
	var limit, uses int
	err = tx.QueryRow(`SELECT id,max_uses,(SELECT count(*) FROM members WHERE link=links.id)
 FROM links WHERE digest=? AND revoked=0 AND expires>?`, c.token[:], s.now().Unix()).Scan(&id, &limit, &uses)
	if errors.Is(err, sql.ErrNoRows) {
		return reservation{}, "inactive"
	}
	if err != nil {
		return reservation{}, unavailable
	}
	var existing reservation
	err = tx.QueryRow(`SELECT origin,assignment FROM members WHERE link=? AND browser=?`, id, c.browser[:]).Scan(&existing.origin, &existing.assignment)
	if err == nil {
		return existing, ""
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return reservation{}, unavailable
	}
	if limit > 0 && uses >= limit {
		return reservation{}, "full"
	}
	if origin == "" {
		return reservation{}, ""
	}
	r := reservation{origin: origin, assignment: rand.Text(), fresh: true}
	res, err := tx.Exec(`INSERT INTO members VALUES(?,?,?,?,?,?) ON CONFLICT(origin) DO NOTHING`, rand.Text(), id, c.browser[:], c.name, origin, r.assignment)
	if err != nil {
		return reservation{}, unavailable
	}
	n, err := res.RowsAffected()
	if err != nil || tx.Commit() != nil {
		return reservation{}, unavailable
	}
	if n == 0 {
		return reservation{}, ""
	}
	return r, ""
}

func (s *Service) allocate(ctx context.Context, c claim) (reservation, string) {
	r, code := s.reserve(ctx, c, "")
	if r.origin != "" || code != "" {
		return r, code
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var origins []string
	for origin := range s.keys {
		var taken bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM members WHERE origin=?)", origin).Scan(&taken); err != nil {
			return reservation{}, unavailable
		}
		if !taken {
			origins = append(origins, origin)
		}
	}
	results := s.probe(ctx, origins)
	failure := "capacity"
	for range origins {
		p := <-results
		if p.State == "" {
			failure = unavailable
		}
		if p.State != "available" {
			continue
		}
		r, code = s.reserve(ctx, c, p.origin)
		if code != "" || r.origin != "" {
			return r, code
		}
	}
	// Another request for this browser may have taken the last slot.
	r, code = s.reserve(ctx, c, "")
	if r.origin == "" && code == "" {
		code = failure
	}
	return r, code
}

type handoff struct {
	Origin string `json:"origin"`
	Invite string `json:"invite,omitempty"`
}

func (s *Service) join(ctx context.Context, token, browser, name string) (any, string) {
	c := claim{sha256.Sum256([]byte(token)), sha256.Sum256([]byte(browser)), name}
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM links WHERE digest=? AND revoked=0 AND expires>?`, c.token[:], s.now().Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, s.joinBudget("", "inactive")
	}
	if err != nil {
		return nil, unavailable
	}
	if code := s.joinBudget(id, ""); code != "" {
		return nil, code
	}
	select {
	case s.joins <- struct{}{}:
		defer func() { <-s.joins }()
	default:
		return nil, "busy"
	}
	r, code := s.allocate(ctx, c)
	if code != "" {
		return nil, code
	}
	if !r.fresh {
		current, code := s.control(ctx, r.origin, command{Action: "status"})
		if code != "" {
			return nil, code
		}
		if current.State != "available" && current.Assignment != r.assignment {
			return nil, unavailable
		}
		switch current.State {
		case "joined":
			return handoff{Origin: r.origin}, ""
		case "suspended", "retired":
			return nil, current.State
		}
	}
	// Once committed, finish the bounded assignment even if the browser
	// disconnects. The same browser can then retrieve a replacement invite.
	out, code := s.control(context.WithoutCancel(ctx), r.origin, command{Action: "assign", Assignment: r.assignment})
	if code != "" {
		return nil, code
	}
	return handoff{r.origin, out.Invite}, ""
}
