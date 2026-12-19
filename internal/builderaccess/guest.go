package builderaccess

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
	"strings"
	"time"
)

type GuestConfig struct {
	digest        [32]byte
	operator      string
	MaxDailyCalls int
}

// NewGuestConfig validates the slot's operator and retains only a digest
// of the authorization header. The caller sets MaxDailyCalls before Open.
func NewGuestConfig(token, operator string, slots ...string) (*GuestConfig, error) {
	u, err := origin(operator)
	if err != nil || u.Scheme != "https" || !opaque(token, 32) {
		return nil, errors.New("guest requires a strong slot token and a canonical HTTPS operator origin")
	}
	for _, raw := range slots {
		slot, err := url.Parse(raw)
		if err != nil || strings.EqualFold(slot.Hostname(), u.Hostname()) {
			return nil, errors.New("operator requires a separate hostname")
		}
	}
	return &GuestConfig{digest: sha256.Sum256([]byte("Bearer " + token)), operator: operator}, nil
}

// Require a random, URL-safe identifier; reject obvious placeholders.
func opaque(v string, minLen int) bool {
	if len(v) < minLen || len(v) > 128 {
		return false
	}
	seen := map[rune]bool{}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
		seen[c] = true
	}
	return len(seen) >= 8
}

func (g *GuestConfig) validate() error {
	if g.digest == [32]byte{} || g.operator == "" || g.MaxDailyCalls < 0 {
		return errors.New("invalid guest configuration")
	}
	return nil
}

// Inspect the whole data root before initializing access. Reject symlinks
// even on the way to a nonexistent directory.
func freshGuestDir(root string) (bool, error) {
	for path := root; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if err == nil && !info.IsDir() {
			return false, errors.New("guest data path must contain only real directories")
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return false, err
	}
	entries, err := os.ReadDir(root)
	return len(entries) == 0, err
}

// Never initialize or migrate a nonempty directory to check its role.
func existingGuestDB(dir string) (*sql.DB, error) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, errors.New("guest requires a fresh or managed installation")
	}
	path := filepath.Join(dir, "access.sqlite")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("guest requires an existing access database")
	}
	return openAccessDB(dir, "rw")
}

// RecoverGuest cannot bootstrap a standalone workspace by mistake.
func RecoverGuest(root string) (string, error) {
	if root == "" {
		return "", errors.New("workspace data directory required")
	}
	dir, err := filepath.Abs(filepath.Join(root, "builder-access"))
	if err != nil {
		return "", err
	}
	db, err := existingGuestDB(dir)
	if err != nil {
		return "", err
	}
	defer db.Close()
	if err := checkRole(db, true); err != nil {
		return "", err
	}
	return issueCode(db, true)
}

// Never silently downgrade a guest when its environment settings disappear.
func checkRole(db *sql.DB, guest bool) error {
	var managed bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM guest)`).Scan(&managed); err != nil {
		return err
	}
	if managed != guest {
		return errors.New("workspace role mismatch: guests require a fresh installation and guest configuration")
	}
	return nil
}

func (s *Service) active() bool {
	if s.guest == nil {
		return true
	}
	var active bool
	return s.db.QueryRow(`SELECT state='active' FROM guest WHERE id=1`).Scan(&active) == nil && active
}

// Bind admitted traffic (including event streams) to this activation.
// Never hold the lifecycle lock while waiting for the app or the client.
func (s *Service) admitTraffic(r *http.Request) (*http.Request, func()) {
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	if !s.active() || strings.HasPrefix(r.URL.Path, "/api/guest/") {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.traffic, cancel)
	return r.WithContext(ctx), func() { stop(); cancel() }
}

// Editor and Preview check their respective hosts before admission.
func (s *Service) admit(w http.ResponseWriter, r *http.Request) (*http.Request, func()) {
	req, done := s.admitTraffic(r)
	if req == nil {
		if r.Host == s.editor.Host && r.Method == "GET" && r.URL.RequestURI() == "/" {
			http.Error(w, "This workspace is unavailable. Contact the person who invited you.", http.StatusForbidden)
		} else {
			w.WriteHeader(403)
		}
	}
	return req, done
}

func (s *Service) Live(next http.Handler) http.Handler {
	if s.guest == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done := s.admitTraffic(r)
		if r == nil {
			w.WriteHeader(403)
			return
		}
		defer done()
		next.ServeHTTP(w, r)
	})
}

// DailyCalls supplies the current cap. Failure to read it disables spending.
func (s *Service) DailyCalls() int {
	var daily int
	if s.guest == nil || s.db.QueryRow(`SELECT daily FROM guest WHERE id=1 AND state='active'`).Scan(&daily) != nil {
		return 0
	}
	return max(0, min(s.guest.MaxDailyCalls, daily))
}

type controlRequest struct {
	Action     string `json:"action"`
	Assignment string `json:"assignment"`
	DailyCalls int    `json:"dailyCalls"`
}

type guestStatus struct {
	Assignment    string `json:"assignment"`
	State         string `json:"state"`
	DailyCalls    int    `json:"dailyCalls"`
	MaxDailyCalls int    `json:"maxDailyCalls"`
	Invite        string `json:"invite,omitempty"`
}

// The durable active state becomes joined in the same commit that stores
// the first passkey. All subsequent mutations require the original ID.
func (s *Service) transition(in controlRequest) (guestStatus, int) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	var out guestStatus
	tx, err := s.db.Begin()
	if err != nil {
		return out, 503
	}
	defer tx.Rollback()
	var joined bool
	err = tx.QueryRow(`SELECT assignment,state,daily,EXISTS(SELECT 1 FROM builder WHERE credentials IS NOT NULL) FROM guest WHERE id=1`).Scan(&out.Assignment, &out.State, &out.DailyCalls, &joined)
	if err != nil {
		return out, 503
	}
	out.MaxDailyCalls = s.guest.MaxDailyCalls
	if in.DailyCalls < 0 || in.DailyCalls > out.MaxDailyCalls {
		return out, 400
	}
	if in.Action != "status" {
		if !opaque(in.Assignment, 26) || sha256.Sum256([]byte("Bearer "+in.Assignment)) == s.guest.digest {
			return out, 400
		}
		if out.State == "retired" || out.Assignment != in.Assignment && !(in.Action == "assign" && out.State == "available") {
			return out, 409
		}
		switch in.Action {
		case "assign":
			if joined || out.State == "suspended" {
				return out, 409
			}
			if out.State == "available" {
				out.Assignment = in.Assignment
				out.DailyCalls = in.DailyCalls
			}
			out.State = "active"
			out.Invite = rand.Text()
			hash := sha256.Sum256([]byte(out.Invite))
			_, err = tx.Exec(`INSERT INTO builder VALUES(1,?,1,NULL,?,?)
 ON CONFLICT(id) DO UPDATE SET handle=excluded.handle,revision=revision+1,invite=excluded.invite,expires=excluded.expires`, rand.Text(), hash[:], s.now().Add(15*time.Minute).Unix())
		case "limit":
			out.DailyCalls = in.DailyCalls
		case "resume":
			if out.State != "suspended" {
				return out, 409
			}
			out.State = "active"
		case "suspend", "retire":
			out.State = "suspended"
			if in.Action == "retire" {
				out.State = "retired"
			}
			_, err = tx.Exec(`UPDATE builder SET revision=revision+1,invite=NULL,expires=0 WHERE id=1`)
		default:
			return out, 400
		}
		if err != nil {
			return out, 503
		}
		if _, err = tx.Exec(`UPDATE guest SET state=?,assignment=?,daily=? WHERE id=1`, out.State, out.Assignment, out.DailyCalls); err != nil || tx.Commit() != nil {
			return out, 503
		}
		if out.State == "suspended" || out.State == "retired" {
			s.cancelTraffic()
			s.traffic, s.cancelTraffic = context.WithCancel(context.Background())
			s.mu.Lock()
			clear(s.pending)
			clear(s.sessions)
			clear(s.grants)
			clear(s.previews)
			s.mu.Unlock()
		}
	}
	if out.State == "active" {
		out.State = "pending"
		if joined {
			out.State = "joined"
		}
	}
	out.DailyCalls = min(out.DailyCalls, out.MaxDailyCalls)
	return out, 200
}
