// Package auth is the built-in end-user authentication of a users block
// (decision #31, #32; docs/stack.md "End-user auth"): email and password,
// server-side sessions and roles, all in SQLite. It consumes compiled
// resources only and never imports model or llm.
//
// # Storage
//
// One SQLite file per environment and per users block:
// <Config.Dir>/<env>/<users block ID>.sqlite. A Service serves one environment (Config.Env, draft by default); prod has a service of its own.
// Tables: users (id, email, password_hash, roles, created_at) and sessions
// (token_hash, user_id, created_at, last_seen_at, expires_at). The file is
// created when the graph is applied and is never deleted: removing a users
// block leaves its file behind, and the operator removes it.
//
// # Endpoints
//
// A frontend connected to a users block by an identity edge gets
// <mount>/auth/{signup,signin,signout,me} on the apps address (the compiler
// emits an auth.binding resource for the edge; reconcile/caddy adds the
// route). All bodies are JSON.
//
//	POST /signup   {email, password}  201 {user} + session cookie
//	POST /signin   {email, password}  200 {user} + session cookie, 401 generic
//	POST /signout                     204, revokes the session, clears the cookie
//	GET  /me                          200 {user} or 401
//
// # Sessions and cookies
//
// A session token is 32 random bytes, base64url; only its SHA-256 is stored.
// The cookie "schematic_session_<frontend hash>" (CookieName; one per frontend, and a session is accepted only for the frontend that issued it) is HttpOnly, SameSite=Lax, Path=<mount>/ and
// Secure when Caddy saw HTTPS. A session ends at an absolute expiry (default
// 30 days) or after an idle period (default 7 days), or on sign-out.
//
// # CSRF
//
// Every POST is refused unless it is same-origin: Sec-Fetch-Site must be
// same-origin or none, and an Origin header, when present, must name the
// request's Host (SameOrigin). A request carrying neither header is a
// non-browser client and is allowed. SameSite=Lax is the second layer.
//
// # Trust boundary
//
// Like the Data API, the handler trusts the headers that embedded Caddy
// overwrites on every route that forwards here (HeaderEnvironment,
// HeaderConsumer, HeaderMount, HeaderScheme, HeaderClient) and must be
// reachable only through those routes.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lawzava/schematic/compile"
)

// Header names. The values equal reconcile/caddy's (a test checks it).
const (
	HeaderEnvironment = "X-Schematic-Environment"
	HeaderConsumer    = "X-Schematic-Consumer"
	// HeaderMount is the path the frontend is mounted at, as the client sees
	// it ("/draft/web", or "" at the root). It scopes the session cookie.
	HeaderMount = "X-Schematic-Mount"
	// HeaderScheme is the scheme Caddy served the request on.
	HeaderScheme = "X-Schematic-Scheme"
	// HeaderClient is the client address Caddy saw.
	HeaderClient = "X-Schematic-Client"
)

// CookiePrefix starts the name of every session cookie.
const CookiePrefix = "schematic_session_"

// CookieName is the session cookie of one frontend (consumer block). The name
// differs per frontend, so a cookie that one frontend set (its Path may cover
// another's) is never read, replaced or cleared as another's. Each session row
// also records the consumer that issued it and is accepted for that one only.
func CookieName(consumer string) string {
	sum := sha256.Sum256([]byte(consumer))
	return CookiePrefix + hex.EncodeToString(sum[:6])
}

const (
	envDraft = "draft"
	envProd  = "prod"

	minPassword = 8
	maxPassword = 256
	maxEmail    = 254
	maxBody     = 8 << 10

	// touchInterval limits how often a session's last use is written.
	touchInterval = time.Minute
)

// Config configures a Service. Only Dir is required.
type Config struct {
	// Dir holds the per-environment users databases.
	Dir string
	// Env is the environment this service serves: "draft" (the default) or
	// "prod". A Service never reads or writes another environment's users or
	// sessions (M5.1).
	Env    string
	Logger *slog.Logger
	// Now is the clock; default time.Now.
	Now func() time.Time
	// Argon is the cost of new password hashes; default DefaultArgon2.
	Argon Argon2Params
	// IdleTimeout and AbsoluteTimeout end a session; defaults 7 and 30 days.
	IdleTimeout     time.Duration
	AbsoluteTimeout time.Duration
	Limits          Limits
	// MaxConcurrentHashes bounds simultaneous argon2 computations; default 4.
	MaxConcurrentHashes int
}

// Service serves the auth endpoints and resolves sessions for the Data API.
type Service struct {
	cfg     Config
	env     string
	log     *slog.Logger
	now     func() time.Time
	lim     *limiter
	hashSem chan struct{}
	dummy   string // a hash of nothing real, verified for unknown emails

	state atomic.Pointer[state]

	mu     sync.Mutex // guards stores and serializes Apply
	stores map[string]*store
}

// state is immutable once published.
type state struct {
	blocks   map[string]*block // "<env>/<users ID>"
	bindings map[string]string // "<env>/<consumer>" -> users ID
}

type block struct {
	id     string
	roles  map[string]bool
	signup []string
	store  *store
}

// New returns a Service with no blocks; Apply adds them.
func New(cfg Config) (*Service, error) {
	if cfg.Dir == "" {
		return nil, errors.New("auth: a directory is required")
	}
	if cfg.Env == "" {
		cfg.Env = envDraft
	}
	if cfg.Env != envDraft && cfg.Env != envProd {
		return nil, fmt.Errorf("auth: environment must be draft or prod, got %q", cfg.Env)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Argon == (Argon2Params{}) {
		cfg.Argon = DefaultArgon2()
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 7 * 24 * time.Hour
	}
	if cfg.AbsoluteTimeout <= 0 {
		cfg.AbsoluteTimeout = 30 * 24 * time.Hour
	}
	if cfg.MaxConcurrentHashes <= 0 {
		cfg.MaxConcurrentHashes = 4
	}
	cfg.Limits = cfg.Limits.withDefaults()
	dummy, err := HashPassword("not-a-real-"+"password", cfg.Argon)
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg: cfg, env: cfg.Env, log: cfg.Logger, now: cfg.Now, lim: newLimiter(cfg.Now),
		hashSem: make(chan struct{}, cfg.MaxConcurrentHashes), dummy: dummy,
		stores: map[string]*store{},
	}
	s.state.Store(&state{blocks: map[string]*block{}, bindings: map[string]string{}})
	return s, nil
}

// Close closes every users database.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first error
	for k, st := range s.stores {
		if err := st.close(); err != nil && first == nil {
			first = err
		}
		delete(s.stores, k)
	}
	return first
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// fileName maps a block ID to a file name that cannot escape the directory.
func fileName(id string) string {
	if safeName.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "h-" + hex.EncodeToString(sum[:16])
}

// Apply prepares and commits a graph in one step.
func (s *Service) Apply(g compile.ResourceGraph) error {
	p, err := s.Prepare(g)
	if err != nil {
		return err
	}
	p.Commit()
	return nil
}

// Prepared is a validated graph that Commit makes the served set.
type Prepared struct {
	s    *Service
	next *state
}

// Commit publishes the prepared users blocks and bindings. It cannot fail, so
// a caller can order it after the steps that can (loading Caddy). Commit the
// Prepared values of one Service in the order they were prepared.
func (p *Prepared) Commit() { p.s.state.Store(p.next) }

// Prepare validates the users blocks and identity bindings of a resource graph
// and opens, creating when needed, a database for each users block, without
// changing what is served. It refuses a graph of another environment than the
// service's own.
func (s *Service) Prepare(g compile.ResourceGraph) (*Prepared, error) {
	if g.Environment != s.env {
		return nil, fmt.Errorf("auth: this service serves the %s environment (got a %q graph)", s.env, g.Environment)
	}
	next := &state{blocks: map[string]*block{}, bindings: map[string]string{}}
	type binding struct{ consumer, users string }
	var bindings []binding
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range g.Resources {
		switch r.Kind {
		case "users.auth":
			var spec struct {
				Provider    string                  `json:"provider"`
				Roles       []struct{ Name string } `json:"roles"`
				SignupRoles []string                `json:"signupRoles"`
			}
			if err := json.Unmarshal(r.Spec, &spec); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			if spec.Provider != "" && spec.Provider != "email-password" {
				return nil, fmt.Errorf("%s: unsupported provider %q", r.Key, spec.Provider)
			}
			b := &block{id: r.Owner, roles: map[string]bool{}, signup: slices.Clone(spec.SignupRoles)}
			for _, role := range spec.Roles {
				b.roles[role.Name] = true
			}
			for _, role := range b.signup {
				if !b.roles[role] {
					return nil, fmt.Errorf("%s: signup role %q is not defined", r.Key, role)
				}
			}
			slices.Sort(b.signup)
			key := s.env + "/" + r.Owner
			st := s.stores[key]
			if st == nil {
				var err error
				st, err = openStore(filepath.Join(s.cfg.Dir, s.env, fileName(r.Owner)+".sqlite"))
				if err != nil {
					return nil, fmt.Errorf("%s: %w", r.Key, err)
				}
				s.stores[key] = st
			}
			b.store = st
			next.blocks[key] = b
		case "auth.binding":
			var spec struct{ Consumer, Users string }
			if err := json.Unmarshal(r.Spec, &spec); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			if spec.Consumer == "" || spec.Users == "" {
				return nil, fmt.Errorf("%s: binding needs a consumer and a users block", r.Key)
			}
			bindings = append(bindings, binding{spec.Consumer, spec.Users})
		}
	}
	for _, b := range bindings {
		if next.blocks[s.env+"/"+b.users] == nil {
			return nil, fmt.Errorf("auth: %s is bound to users block %s, which is not in the graph", b.consumer, b.users)
		}
		next.bindings[s.env+"/"+b.consumer] = b.users
	}
	return &Prepared{s: s, next: next}, nil
}

// Session resolves the signed-in user of request r against a users block and
// returns the user ID. It touches the session's last use. Only the draft
// environment exists.
//
// consumer is the frontend the request came through. Only that frontend's own
// cookie is read, and only a session it issued is accepted.
func (s *Service) Session(env, usersID, consumer string, r *http.Request) (string, bool) {
	u, ok := s.session(r.Context(), env, usersID, consumer, r)
	return u.ID, ok
}

func (s *Service) session(ctx context.Context, env, usersID, consumer string, r *http.Request) (userRow, bool) {
	if env != s.env || consumer == "" {
		return userRow{}, false
	}
	blk := s.state.Load().blocks[env+"/"+usersID]
	if blk == nil {
		return userRow{}, false
	}
	c, err := r.Cookie(CookieName(consumer))
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return userRow{}, false
	}
	th := tokenHash(c.Value)
	row, err := blk.store.session(ctx, th)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.log.Error("auth: session lookup failed", "users", usersID, "err", err)
		}
		return userRow{}, false
	}
	if row.consumer != consumer {
		return userRow{}, false
	}
	now := s.now().Unix()
	if now >= row.expires || now-row.lastSeen >= int64(s.cfg.IdleTimeout/time.Second) {
		_ = blk.store.deleteSession(ctx, th, consumer)
		return userRow{}, false
	}
	if now-row.lastSeen >= int64(touchInterval/time.Second) {
		if err := blk.store.touchSession(ctx, th, now); err != nil {
			s.log.Error("auth: session touch failed", "users", usersID, "err", err)
		}
	}
	row.user.Roles = blk.visibleRoles(row.user.Roles)
	return row.user, true
}

// SetRoles replaces a user's roles. Every role must be defined by the block.
// It is the operator's call (and later a logic step's); no endpoint reaches it.
func (s *Service) SetRoles(env, usersID, userID string, roles []string) error {
	if env != s.env {
		return fmt.Errorf("auth: this service serves the %s environment only", s.env)
	}
	blk := s.state.Load().blocks[env+"/"+usersID]
	if blk == nil {
		return fmt.Errorf("auth: unknown users block %q", usersID)
	}
	for _, r := range roles {
		if !blk.roles[r] {
			return fmt.Errorf("auth: role %q is not defined by users block %q", r, usersID)
		}
	}
	roles = slices.Clone(roles)
	slices.Sort(roles)
	roles = slices.Compact(roles)
	if err := blk.store.setRoles(context.Background(), userID, roles); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("auth: unknown user %q", userID)
		}
		return err
	}
	return nil
}

// visibleRoles keeps the roles the block currently defines, sorted.
func (b *block) visibleRoles(roles []string) []string {
	out := []string{}
	for _, r := range roles {
		if b.roles[r] {
			out = append(out, r)
		}
	}
	slices.Sort(out)
	return out
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func newUserID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// SameOrigin reports whether a request may change state: it is not marked
// cross-site by the browser, and its Origin, when sent, names this host. A
// request without either header comes from a non-browser client.
func SameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if origin == "null" {
		return false
	}
	// Compare host and port; the scheme is the proxy's business (a TLS
	// terminator in front makes Caddy see http while the browser sees https).
	_, host, ok := strings.Cut(origin, "://")
	if !ok {
		return false
	}
	return strings.EqualFold(host, r.Host)
}

type apiError struct {
	status int
	msg    string
	retry  time.Duration
}

func fail(status int, msg string) *apiError { return &apiError{status: status, msg: msg} }

var (
	errInvalidLogin = fail(http.StatusUnauthorized, "invalid email or password")
	errNotSignedIn  = fail(http.StatusUnauthorized, "not signed in")
	errCrossSite    = fail(http.StatusForbidden, "cross-site request refused")
	errNoIdentity   = fail(http.StatusForbidden, "no identity edge connects this caller to a users block; add an identity edge to a users block")
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"response could not be encoded"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeError(w http.ResponseWriter, e *apiError) {
	if e.retry > 0 {
		secs := int((e.retry + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	}
	writeJSON(w, e.status, map[string]string{"error": e.msg})
}

type userJSON struct {
	ID    string   `json:"id"`
	Email string   `json:"email"`
	Roles []string `json:"roles"`
}

func (b *block) userJSON(u userRow) map[string]userJSON {
	return map[string]userJSON{"user": {ID: u.ID, Email: u.Email, Roles: b.visibleRoles(u.Roles)}}
}

// ServeHTTP serves the auth endpoints. Paths are relative to the frontend's
// auth mount (/signup, /signin, /signout, /me).
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if env := r.Header.Get(HeaderEnvironment); env != s.env {
		writeError(w, fail(http.StatusForbidden, "this authentication service serves the "+s.env+" environment only"))
		return
	}
	st := s.state.Load()
	consumer := r.Header.Get(HeaderConsumer)
	usersID := st.bindings[s.env+"/"+consumer]
	blk := st.blocks[s.env+"/"+usersID]
	if consumer == "" || blk == nil {
		writeError(w, errNoIdentity)
		return
	}
	var handle func(http.ResponseWriter, *http.Request, *block)
	method := http.MethodPost
	switch r.URL.Path {
	case "/signup":
		handle = s.signUp
	case "/signin":
		handle = s.signIn
	case "/signout":
		handle = s.signOut
	case "/me":
		handle, method = s.me, http.MethodGet
	default:
		writeError(w, fail(http.StatusNotFound, "unknown path; use /signup, /signin, /signout or /me"))
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeError(w, fail(http.StatusMethodNotAllowed, "method not allowed"))
		return
	}
	if method == http.MethodPost && !SameOrigin(r) {
		writeError(w, errCrossSite)
		return
	}
	handle(w, r, blk)
}

func clientOf(r *http.Request) string {
	if c := r.Header.Get(HeaderClient); c != "" {
		return c
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Service) readCredentials(w http.ResponseWriter, r *http.Request) (email, password string, e *apiError) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return "", "", fail(http.StatusUnsupportedMediaType, "send Content-Type: application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := dec.Decode(&body); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return "", "", fail(http.StatusRequestEntityTooLarge, "request body is too large")
		}
		return "", "", fail(http.StatusBadRequest, "body must be a JSON object with email and password")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", "", fail(http.StatusBadRequest, "body must be a JSON object with email and password")
	}
	if body.Email == "" || body.Password == "" {
		return "", "", fail(http.StatusBadRequest, "email and password are required")
	}
	return normalizeEmail(body.Email), body.Password, nil
}

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func validEmail(e string) bool {
	if e == "" || len(e) > maxEmail {
		return false
	}
	a, err := mail.ParseAddress(e)
	return err == nil && a.Name == "" && a.Address == e
}

// hash runs fn while holding one of the argon2 slots.
func (s *Service) withHashSlot(ctx context.Context, fn func()) error {
	select {
	case s.hashSem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.hashSem }()
	fn()
	return nil
}

func (s *Service) emailKey(b *block, email string) string {
	sum := sha256.Sum256([]byte(email))
	return "e|" + b.id + "|" + hex.EncodeToString(sum[:16])
}

func (s *Service) signUp(w http.ResponseWriter, r *http.Request, b *block) {
	client := clientOf(r)
	lim := s.cfg.Limits
	if ok, retry := s.lim.take("u|"+b.id+"|"+client, lim.SignupPerClient, lim.SignupWindow); !ok {
		s.log.Warn("auth: sign-up rate limited", "users", b.id, "client", client)
		writeError(w, &apiError{status: http.StatusTooManyRequests, msg: "too many attempts; try again later", retry: retry})
		return
	}
	email, password, e := s.readCredentials(w, r)
	if e != nil {
		writeError(w, e)
		return
	}
	if !validEmail(email) {
		writeError(w, fail(http.StatusBadRequest, "enter a valid email address"))
		return
	}
	if len(password) < minPassword || len(password) > maxPassword {
		writeError(w, fail(http.StatusBadRequest, "the password must be "+strconv.Itoa(minPassword)+" to "+strconv.Itoa(maxPassword)+" bytes"))
		return
	}
	var hash string
	var herr error
	if err := s.withHashSlot(r.Context(), func() { hash, herr = HashPassword(password, s.cfg.Argon) }); err != nil || herr != nil {
		s.log.Error("auth: hashing failed", "users", b.id, "err", errors.Join(err, herr))
		writeError(w, fail(http.StatusServiceUnavailable, "try again later"))
		return
	}
	id, err := newUserID()
	if err != nil {
		writeError(w, fail(http.StatusInternalServerError, "could not create the account"))
		return
	}
	u := userRow{ID: id, Email: email, Hash: hash, Roles: slices.Clone(b.signup)}
	if err := b.store.createUser(r.Context(), u, s.now().Unix()); err != nil {
		if errors.Is(err, errExists) {
			// Without email confirmation a duplicate has to be reported.
			writeError(w, fail(http.StatusConflict, "could not create an account with these details"))
			return
		}
		s.log.Error("auth: create user failed", "users", b.id, "err", err)
		writeError(w, fail(http.StatusInternalServerError, "could not create the account"))
		return
	}
	if e := s.startSession(w, r, b, u); e != nil {
		writeError(w, e)
		return
	}
	writeJSON(w, http.StatusCreated, b.userJSON(u))
}

func (s *Service) signIn(w http.ResponseWriter, r *http.Request, b *block) {
	client := clientOf(r)
	lim := s.cfg.Limits
	email, password, e := s.readCredentials(w, r)
	if e != nil {
		writeError(w, e)
		return
	}
	// Count the attempt before looking at the password or at whether the email
	// exists, so the limit answers the same either way.
	ek, ck := s.emailKey(b, email), "c|"+b.id+"|"+client
	if ok, retry := s.lim.take(ek, lim.SigninPerEmail, lim.Window); !ok {
		s.limited(w, b, client, retry)
		return
	}
	if ok, retry := s.lim.take(ck, lim.SigninPerClient, lim.Window); !ok {
		s.lim.refund(ek)
		s.limited(w, b, client, retry)
		return
	}
	u, err := b.store.userByEmail(r.Context(), email)
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.lim.refund(ek)
		s.lim.refund(ck)
		s.log.Error("auth: user lookup failed", "users", b.id, "err", err)
		writeError(w, fail(http.StatusServiceUnavailable, "try again later"))
		return
	}
	// An unknown email still pays for one argon2 verification, so the response
	// time does not tell the two cases apart. An over-long password is refused
	// before any hashing (it cannot be a real one).
	good := false
	if len(password) <= maxPassword {
		stored := s.dummy
		if known {
			stored = u.Hash
		}
		if err := s.withHashSlot(r.Context(), func() { good = VerifyPassword(password, stored) && known }); err != nil {
			s.lim.refund(ek)
			s.lim.refund(ck)
			writeError(w, fail(http.StatusServiceUnavailable, "try again later"))
			return
		}
	}
	if !good {
		writeError(w, errInvalidLogin)
		return
	}
	s.lim.reset(ek)
	s.lim.refund(ck)
	_ = b.store.sweep(r.Context(), s.now().Unix(), int64(s.cfg.IdleTimeout/time.Second))
	if e := s.startSession(w, r, b, u); e != nil {
		writeError(w, e)
		return
	}
	writeJSON(w, http.StatusOK, b.userJSON(u))
}

func (s *Service) limited(w http.ResponseWriter, b *block, client string, retry time.Duration) {
	s.log.Warn("auth: sign-in rate limited", "users", b.id, "client", client)
	writeError(w, &apiError{status: http.StatusTooManyRequests, msg: "too many attempts; try again later", retry: retry})
}

func (s *Service) startSession(w http.ResponseWriter, r *http.Request, b *block, u userRow) *apiError {
	token, err := newToken()
	if err != nil {
		return fail(http.StatusInternalServerError, "could not start a session")
	}
	now := s.now()
	expires := now.Add(s.cfg.AbsoluteTimeout)
	if err := b.store.createSession(r.Context(), tokenHash(token), u.ID, r.Header.Get(HeaderConsumer), now.Unix(), expires.Unix()); err != nil {
		s.log.Error("auth: create session failed", "users", b.id, "err", err)
		return fail(http.StatusInternalServerError, "could not start a session")
	}
	c := s.cookie(r, token)
	c.Expires = time.Unix(expires.Unix(), 0).UTC()
	c.MaxAge = int(expires.Unix() - now.Unix())
	http.SetCookie(w, c)
	return nil
}

func (s *Service) cookie(r *http.Request, value string) *http.Cookie {
	return &http.Cookie{
		Name: CookieName(r.Header.Get(HeaderConsumer)), Value: value, Path: cookiePath(r.Header.Get(HeaderMount)),
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.Header.Get(HeaderScheme) == "https" || r.TLS != nil,
	}
}

// cookiePath scopes the cookie to the frontend's mount so two frontends on
// one origin never share a session.
func cookiePath(mount string) string {
	if mount == "" || mount[0] != '/' || strings.ContainsAny(mount, ";,\"\\ \t\r\n") {
		return "/"
	}
	return strings.TrimRight(mount, "/") + "/"
}

func (s *Service) signOut(w http.ResponseWriter, r *http.Request, b *block) {
	consumer := r.Header.Get(HeaderConsumer)
	if c, err := r.Cookie(CookieName(consumer)); err == nil && c.Value != "" {
		// Only this frontend's own session can be revoked through its cookie.
		if err := b.store.deleteSession(r.Context(), tokenHash(c.Value), consumer); err != nil {
			s.log.Error("auth: sign-out failed", "users", b.id, "err", err)
			writeError(w, fail(http.StatusServiceUnavailable, "try again later"))
			return
		}
	}
	clear := s.cookie(r, "")
	clear.MaxAge = -1
	http.SetCookie(w, clear)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) me(w http.ResponseWriter, r *http.Request, b *block) {
	u, ok := s.session(r.Context(), s.env, b.id, r.Header.Get(HeaderConsumer), r)
	if !ok {
		writeError(w, errNotSignedIn)
		return
	}
	writeJSON(w, http.StatusOK, b.userJSON(u))
}
