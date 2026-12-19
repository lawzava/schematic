package landing

import (
	"database/sql"
	_ "embed"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var markup string

//go:embed favicon.svg
var icon string

var page = template.Must(template.New("landing").Parse(markup))

type Site struct {
	db      *sql.DB
	handler http.Handler
	mu      sync.Mutex
	next    time.Time
}

func Open(dir string) (*Site, error) {
	db, err := database(dir, false)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS waitlist (
		email TEXT PRIMARY KEY NOT NULL,
		joined_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
	)`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Site{db: db}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		render(w, http.StatusOK, false, "")
	})
	mux.HandleFunc("GET /joined", func(w http.ResponseWriter, r *http.Request) {
		render(w, http.StatusOK, true, "")
	})
	mux.HandleFunc("POST /waitlist", s.signup)
	mux.HandleFunc("GET /favicon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, icon)
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ok"}`)
	})
	s.handler = http.NewCrossOriginProtection().Handler(mux)
	return s, nil
}

func (s *Site) Close() error { return s.db.Close() }

func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	// Preserve the form's Origin on HTTP when the browser omits Sec-Fetch-Site.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	s.handler.ServeHTTP(w, r)
}

func render(w http.ResponseWriter, code int, joined bool, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	// All content is local. A disconnected client cannot be sent another response.
	_ = page.Execute(w, struct {
		Joined bool
		Error  string
	}{joined, message})
}

// One process-wide budget works behind a proxy without trusting forwarded
// headers or retaining visitor identifiers. Allow 30 at once, then one per second.
func (s *Site) allow(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next.Before(now) {
		s.next = now
	}
	if s.next.Sub(now) >= 30*time.Second {
		return false
	}
	s.next = s.next.Add(time.Second)
	return true
}

var domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validEmail(email string) bool {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || len(email) > 254 || len(local) > 64 || !strings.Contains(domain, ".") {
		return false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if !domainLabel.MatchString(label) {
			return false
		}
	}
	tld := domain[strings.LastIndexByte(domain, '.')+1:]
	if len(tld) < 2 || strings.Trim(tld, "0123456789") == "" {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}

func (s *Site) signup(w http.ResponseWriter, r *http.Request) {
	if !s.allow(time.Now()) {
		w.Header().Set("Retry-After", "30")
		render(w, 429, false, "Too many requests. Wait 30 seconds, then try again.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	err := r.ParseForm()
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		render(w, 413, false, "That submission was too long. Enter just your email address.")
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostForm.Get("email")))
	if err != nil || r.URL.RawQuery != "" || len(r.PostForm) != 1 || len(r.PostForm["email"]) != 1 || !validEmail(email) {
		render(w, 400, false, "Enter one complete email address, including the domain.")
		return
	}
	_, err = s.db.ExecContext(r.Context(), `INSERT INTO waitlist(email) VALUES (?) ON CONFLICT(email) DO NOTHING`, email)
	if err != nil {
		render(w, 503, false, "We couldn’t save your request. Please try again in a minute.")
		return
	}
	http.Redirect(w, r, "/joined#signup", http.StatusSeeOther)
}
