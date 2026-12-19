package builderaccess

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

func cookieName(u *url.URL, kind string) string {
	if u.Scheme == "https" {
		return "__Host-schematic-" + kind
	}
	return "schematic-local-" + kind
}

func writeCookie(w http.ResponseWriter, u *url.URL, kind, value string, ttl time.Duration) {
	age := -1
	if ttl > 0 {
		age = max(1, int(ttl/time.Second))
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName(u, kind), Value: value, Path: "/", MaxAge: age,
		Secure: u.Scheme == "https", HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func readCookie(r *http.Request, u *url.URL, kind string) string {
	cs := r.CookiesNamed(cookieName(u, kind))
	if len(cs) != 1 {
		return ""
	}
	return cs[0].Value
}

// Remove reserved cookies even on public routes. Keep unrelated app cookies.
func forward(w http.ResponseWriter, r *http.Request, next http.Handler) {
	r = r.Clone(r.Context())
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if !strings.HasPrefix(c.Name, "__Host-schematic-") && !strings.HasPrefix(c.Name, "schematic-local-") {
			r.AddCookie(c)
		}
	}
	next.ServeHTTP(w, r)
}

// Called with mu held after pruning. Evict unapproved requests before
// authorised grants, then earliest expiry, breaking ties by map key.
func makeRoom[T any](records map[string]T, limit int, rank func(T) (bool, time.Time)) {
	if len(records) < limit {
		return
	}
	var victim string
	var priority bool
	var expiry time.Time
	for k, v := range records {
		keep, expires := rank(v)
		if victim == "" || (!keep && priority) || (keep == priority &&
			(expires.Before(expiry) || expires.Equal(expiry) && k < victim)) {
			victim, priority, expiry = k, keep, expires
		}
	}
	delete(records, victim)
}

// Called with mu held. Bound both the lifetime and the number of records.
func (s *Service) prune() {
	now := s.now()
	for k, c := range s.pending {
		if !now.Before(c.expires) {
			delete(s.pending, k)
		}
	}
	for k, v := range s.sessions {
		if !now.Before(v.expires) {
			delete(s.sessions, k)
		}
	}
	for _, m := range []map[string]permit{s.grants, s.previews} {
		for k, v := range m {
			if !now.Before(v.expires) || v.parent != "" && s.sessions[v.parent].handle == "" {
				delete(m, k)
			}
		}
	}
}

func (s *Service) valid(token string) bool {
	v, ok := s.sessions[token]
	if !ok || !s.now().Before(v.expires) {
		return false
	}
	if s.local {
		return localHandle(s.db) == v.handle
	}
	var handle string
	return s.db.QueryRow("SELECT handle FROM builder WHERE id=1").Scan(&handle) == nil && handle == v.handle
}

func (s *Service) signedIn(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.valid(readCookie(r, s.editor, "builder"))
}

func fromEditor(r *http.Request, origin string) bool {
	return len(r.Header.Values("Origin")) == 1 && r.Header.Get("Origin") == origin
}

func (s *Service) agent(r *http.Request) bool {
	if s.mcp == [32]byte{} || len(r.Header.Values("Authorization")) != 1 || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		return false
	}
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t,") {
		return false
	}
	h := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(h[:], s.mcp[:]) == 1
}

// Editor must wrap the entire editor mux, including /mcp. The ingress must
// enforce the configured transport and preserve the original Host.
func (s *Service) Editor(next http.Handler) http.Handler {
	return s.EditorWithInvitations(next, nil)
}

type Invitations interface {
	http.Handler
	Session(http.ResponseWriter, *http.Request)
}

func (s *Service) EditorWithInvitations(next http.Handler, operator Invitations) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method == "GET" && (r.URL.RequestURI() == "/api/health" || r.URL.RequestURI() == "/api/ready") {
			forward(w, r, next)
			return
		}
		if r.Host != s.editor.Host || s.local && !directLocal(r) {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		if operator != nil && (path == "/" || path == "/index.html") {
			// A cross-origin enrollment form needs its HTTPS Origin.
			w.Header().Set("Referrer-Policy", "strict-origin")
		}
		w.Header().Set("X-Frame-Options", "DENY")
		if s.guest != nil {
			w.Header().Set("Cache-Control", "no-store")
			switch path {
			case "/api/guest/control":
				s.control(w, r)
				return
			case "/api/guest/accept":
				s.accept(w, r)
				return
			}
			var done func()
			r, done = s.admit(w, r)
			if r == nil {
				return
			}
			defer done()
		}
		if mcpPath(path) {
			if r.URL.EscapedPath() != "/mcp" || !s.agent(r) {
				w.WriteHeader(401)
				return
			}
			r = r.Clone(r.Context())
			r.Header.Del("Authorization")
			forward(w, r, next)
			return
		}
		if r.Method == "GET" {
			switch r.URL.RequestURI() {
			case "/favicon.ico":
				w.WriteHeader(http.StatusNoContent)
				return
			case "/", "/index.html", "/wasm.js", "/main.wasm":
				forward(w, r, next)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		invitation := path == "/api/invitations" || strings.HasPrefix(path, "/api/invitations/")
		if invitation && (operator == nil || s.guest != nil || s.local) {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(path, "/api/access/") {
			if operator != nil && !s.local && r.Method == "GET" && r.URL.RequestURI() == "/api/access/session" {
				operator.Session(w, r)
			}
			s.access(w, r)
			return
		}
		publicJoin := invitation && path == "/api/invitations/join" && r.Method == "POST"
		if !publicJoin && !s.signedIn(r) {
			w.WriteHeader(401)
			return
		}
		if s.local && !s.localFetch(r) {
			w.WriteHeader(403)
			return
		}
		if (r.Method != "GET" && r.Method != "HEAD" || len(r.Header.Values("Origin")) != 0) && !fromEditor(r, s.editor.String()) {
			w.WriteHeader(403)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && (invitation || site != "none") {
			w.WriteHeader(403)
			return
		}
		if invitation {
			operator.ServeHTTP(w, r)
			return
		}
		forward(w, r, next)
	})
}

// Only the canonical endpoint can use the agent token. Never dispatch an
// alias with browser credentials, even when a downstream mux cleans paths.
func mcpPath(p string) bool {
	clean := path.Clean(p)
	return clean == "/mcp" || strings.HasPrefix(clean, "/mcp/")
}

const callback = "/.schematic/preview"
const grantTTL = 30 * time.Second

// Preview never forwards a grant, editor session or preview cookie to an
// app. The random request ID keeps the original path and query server-side.
func (s *Service) Preview(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.preview.Host || s.local && !directLocal(r) {
			w.WriteHeader(403)
			return
		}
		if s.guest != nil {
			var done func()
			r, done = s.admit(w, r)
			if r == nil {
				return
			}
			defer done()
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		s.mu.Lock()
		s.prune()
		if r.URL.Path == callback {
			defer s.mu.Unlock()
			s.redeem(w, r)
			return
		}
		p, ok := s.previews[readCookie(r, s.preview, "preview")]
		if ok && s.valid(p.parent) {
			s.mu.Unlock()
			forward(w, r, next)
			return
		}
		defer s.mu.Unlock()
		if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/") || len(r.URL.RequestURI()) > 8192 {
			w.WriteHeader(401)
			return
		}
		makeRoom(s.grants, maxPending, func(p permit) (bool, time.Time) { return p.parent != "", p.expires })
		secret := rand.Text()
		id := requestID(secret)
		s.grants[id] = permit{target: r.URL.RequestURI(), expires: s.now().Add(grantTTL)}
		writeCookie(w, s.preview, "request", secret, grantTTL)
		redirect(w, s.editor.String()+"/api/access/preview?request="+id)
	})
}

// Neither URL in the redirect chain suffices to redeem a grant.
func requestID(secret string) string {
	hash := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(hash[:])
}

func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusSeeOther)
}

func (s *Service) authorizePreview(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	parent := readCookie(r, s.editor, "builder")
	if !s.valid(parent) {
		redirect(w, s.editor.String()+"/")
		return
	}
	id := r.URL.Query().Get("request")
	p, ok := s.grants[id]
	if !ok || p.parent != "" {
		w.WriteHeader(401)
		return
	}
	delete(s.grants, id)
	code := rand.Text()
	p.parent = parent
	p.request = id
	s.grants[code] = p
	redirect(w, s.preview.String()+callback+"?grant="+code)
}

func (s *Service) redeem(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("grant")
	p, ok := s.grants[code]
	if r.Method != "GET" || !ok || p.request == "" || p.request != requestID(readCookie(r, s.preview, "request")) || !s.valid(p.parent) {
		w.WriteHeader(401)
		return
	}
	delete(s.grants, code)
	makeRoom(s.previews, maxPending, func(p permit) (bool, time.Time) { return false, p.expires })
	token := rand.Text()
	s.previews[token] = permit{parent: p.parent, expires: s.sessions[p.parent].expires}
	writeCookie(w, s.preview, "request", "", 0)
	writeCookie(w, s.preview, "preview", token, s.sessions[p.parent].expires.Sub(s.now()))
	redirect(w, s.preview.String()+p.target)
}
