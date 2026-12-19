package auth_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/auth"
	_ "modernc.org/sqlite"
)

const (
	usersSpec = `{"provider":"email-password","roles":[{"id":"r1","name":"admin"},{"id":"r2","name":"member"}],"signupRoles":["member"]}`
	goodPW    = "pw-" + "correct-horse-1"
	badPW     = "pw-" + "wrong-horse-22"
)

// clock is a test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fixture struct {
	t     *testing.T
	svc   *auth.Service
	clock *clock
	dir   string
	logs  *bytes.Buffer
}

func graph(extra ...compile.Resource) compile.ResourceGraph {
	res := []compile.Resource{
		{Key: "users1/auth", Kind: "users.auth", Owner: "users1", Spec: json.RawMessage(usersSpec)},
		{Key: "users2/auth", Kind: "users.auth", Owner: "users2", Spec: json.RawMessage(`{"provider":"email-password"}`)},
		{Key: "fe1/identity.e1", Kind: "auth.binding", Owner: "fe1", Spec: json.RawMessage(`{"consumer":"fe1","users":"users1"}`)},
		{Key: "fe2/identity.e2", Kind: "auth.binding", Owner: "fe2", Spec: json.RawMessage(`{"consumer":"fe2","users":"users2"}`)},
		{Key: "fe3/identity.e3", Kind: "auth.binding", Owner: "fe3", Spec: json.RawMessage(`{"consumer":"fe3","users":"users1"}`)},
	}
	return compile.ResourceGraph{Environment: "draft", Resources: append(res, extra...)}
}

func newFixture(t *testing.T, mod ...func(*auth.Config)) *fixture {
	t.Helper()
	f := &fixture{t: t, clock: &clock{t: time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)}, dir: t.TempDir(), logs: &bytes.Buffer{}}
	cfg := auth.Config{
		Dir:    f.dir,
		Logger: slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:    f.clock.Now,
		Argon:  auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1},
	}
	for _, m := range mod {
		m(&cfg)
	}
	svc, err := auth.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	if err := svc.Apply(graph()); err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

type call struct {
	method, path, body string
	consumer           string
	cookie             string
	extra              []*http.Cookie // further cookies, as a browser would send them
	header             map[string]string
}

func (f *fixture) do(c call) *httptest.ResponseRecorder {
	f.t.Helper()
	if c.method == "" {
		c.method = "POST"
	}
	if c.consumer == "" {
		c.consumer = "fe1"
	}
	req := httptest.NewRequest(c.method, "http://apps.test"+c.path, strings.NewReader(c.body))
	req.Header.Set(auth.HeaderEnvironment, "draft")
	req.Header.Set(auth.HeaderConsumer, c.consumer)
	req.Header.Set(auth.HeaderMount, "/draft/web")
	req.Header.Set(auth.HeaderScheme, "http")
	req.Header.Set(auth.HeaderClient, "198.51.100.7")
	if c.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: auth.CookieName(c.consumer), Value: c.cookie})
	}
	for _, ck := range c.extra {
		req.AddCookie(ck)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.svc.ServeHTTP(w, req)
	return w
}

func creds(email, pw string) string {
	b, _ := json.Marshal(map[string]string{"email": email, "password": pw})
	return string(b)
}

func sessionCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if strings.HasPrefix(c.Name, auth.CookiePrefix) {
			return c
		}
	}
	return nil
}

func code(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
	}
}

type userBody struct {
	User struct {
		ID    string   `json:"id"`
		Email string   `json:"email"`
		Roles []string `json:"roles"`
	} `json:"user"`
	Error string `json:"error"`
}

func decode(t *testing.T, w *httptest.ResponseRecorder) userBody {
	t.Helper()
	var b userBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	return b
}

func (f *fixture) signUp(email, pw string) *http.Cookie {
	f.t.Helper()
	w := f.do(call{path: "/signup", body: creds(email, pw)})
	code(f.t, w, 201)
	c := sessionCookie(w)
	if c == nil {
		f.t.Fatal("sign-up set no session cookie")
	}
	return c
}

// M4.1: sign-up, sign-in, me and sign-out round trip.
func TestM41SignUpSignInMeSignOutRoundTrip(t *testing.T) {
	f := newFixture(t)
	w := f.do(call{path: "/signup", body: creds("Ada@Example.test", goodPW)})
	code(t, w, 201)
	up := decode(t, w)
	if up.User.ID == "" || up.User.Email != "ada@example.test" {
		t.Fatalf("sign-up body %s", w.Body)
	}
	// The first user is not an admin by magic: only the configured signup roles.
	if len(up.User.Roles) != 1 || up.User.Roles[0] != "member" {
		t.Fatalf("roles %v, want [member]", up.User.Roles)
	}
	first := sessionCookie(w)

	// me with the sign-up session.
	w = f.do(call{method: "GET", path: "/me", cookie: first.Value})
	code(t, w, 200)
	if got := decode(t, w); got.User.ID != up.User.ID || got.User.Email != "ada@example.test" {
		t.Fatalf("me %s", w.Body)
	}
	// me without a session.
	code(t, f.do(call{method: "GET", path: "/me"}), 401)

	// sign out revokes that session...
	code(t, f.do(call{path: "/signout", cookie: first.Value}), 204)
	code(t, f.do(call{method: "GET", path: "/me", cookie: first.Value}), 401)

	// ...and sign-in starts a new one (email case does not matter).
	w = f.do(call{path: "/signin", body: creds("ADA@example.test", goodPW)})
	code(t, w, 200)
	second := sessionCookie(w)
	if second == nil || second.Value == first.Value {
		t.Fatal("sign-in must issue a fresh session token")
	}
	code(t, f.do(call{method: "GET", path: "/me", cookie: second.Value}), 200)
	// Sign-out without a session is harmless.
	code(t, f.do(call{path: "/signout"}), 204)
}

// M4.1: a wrong password and an unknown email are indistinguishable.
func TestM41WrongPasswordAndUnknownEmailLookAlike(t *testing.T) {
	f := newFixture(t)
	f.signUp("ada@example.test", goodPW)
	wrong := f.do(call{path: "/signin", body: creds("ada@example.test", badPW)})
	unknown := f.do(call{path: "/signin", body: creds("nobody@example.test", badPW)})
	code(t, wrong, 401)
	code(t, unknown, 401)
	if wrong.Body.String() != unknown.Body.String() {
		t.Fatalf("bodies differ: %q vs %q", wrong.Body, unknown.Body)
	}
	if wrong.Header().Get("Set-Cookie") != "" || unknown.Header().Get("Set-Cookie") != "" {
		t.Fatal("a failed sign-in set a cookie")
	}
	for k := range wrong.Header() {
		if wrong.Header().Get(k) != unknown.Header().Get(k) {
			t.Fatalf("header %s differs", k)
		}
	}
	if !strings.Contains(wrong.Body.String(), "invalid email or password") {
		t.Fatalf("message %s", wrong.Body)
	}
}

// M4.1: sign-in is rate limited per email and per client.
func TestM41SignInRateLimit(t *testing.T) {
	limits := func(c *auth.Config) {
		c.Limits = auth.Limits{SigninPerEmail: 3, SigninPerClient: 5, SignupPerClient: 4, Window: 10 * time.Minute, SignupWindow: time.Hour}
	}
	client := func(n string) map[string]string { return map[string]string{auth.HeaderClient: n} }
	t.Run("per email", func(t *testing.T) {
		f := newFixture(t, limits)
		f.signUp("ada@example.test", goodPW)
		for i := 0; i < 3; i++ {
			code(t, f.do(call{path: "/signin", body: creds("ada@example.test", badPW), header: client("203.0.113." + string(rune('1'+i)))}), 401)
		}
		// A fourth attempt from a fresh client is refused, even with the right password.
		w := f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: client("203.0.113.99")})
		code(t, w, 429)
		if w.Header().Get("Retry-After") == "" {
			t.Fatal("no Retry-After")
		}
		// An unknown email is limited the same way (no existence oracle).
		for i := 0; i < 3; i++ {
			code(t, f.do(call{path: "/signin", body: creds("ghost@example.test", badPW), header: client("203.0.113.50")}), 401)
		}
		code(t, f.do(call{path: "/signin", body: creds("ghost@example.test", badPW), header: client("203.0.113.51")}), 429)
		// The window passes.
		f.clock.Advance(11 * time.Minute)
		code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)}), 200)
	})
	t.Run("per client", func(t *testing.T) {
		f := newFixture(t, limits)
		for i := 0; i < 5; i++ {
			email := "user" + string(rune('a'+i)) + "@example.test"
			code(t, f.do(call{path: "/signin", body: creds(email, badPW)}), 401)
		}
		code(t, f.do(call{path: "/signin", body: creds("userz@example.test", badPW)}), 429)
		// Another client is unaffected.
		code(t, f.do(call{path: "/signin", body: creds("userz@example.test", badPW), header: client("192.0.2.1")}), 401)
	})
	t.Run("a good sign-in resets the email counter", func(t *testing.T) {
		f := newFixture(t, limits)
		f.signUp("ada@example.test", goodPW)
		for round := 0; round < 3; round++ {
			c := client("192.0.2." + string(rune('1'+round)))
			code(t, f.do(call{path: "/signin", body: creds("ada@example.test", badPW), header: c}), 401)
			code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: c}), 200)
		}
	})
	t.Run("sign-up per client", func(t *testing.T) {
		f := newFixture(t, limits)
		for i := 0; i < 4; i++ {
			code(t, f.do(call{path: "/signup", body: creds("new"+string(rune('a'+i))+"@example.test", goodPW)}), 201)
		}
		code(t, f.do(call{path: "/signup", body: creds("newz@example.test", goodPW)}), 429)
	})
}

// M4.1: sessions expire when idle and in absolute terms.
func TestM41SessionExpiry(t *testing.T) {
	f := newFixture(t, func(c *auth.Config) { c.IdleTimeout = time.Hour; c.AbsoluteTimeout = 5 * time.Hour })
	tok := f.signUp("ada@example.test", goodPW).Value
	me := func() int { return f.do(call{method: "GET", path: "/me", cookie: tok}).Code }
	f.clock.Advance(50 * time.Minute)
	if me() != 200 {
		t.Fatal("session should live while active")
	}
	f.clock.Advance(50 * time.Minute) // 50 minutes since last use: still inside the idle window
	if me() != 200 {
		t.Fatal("activity should extend the idle window")
	}
	f.clock.Advance(61 * time.Minute) // idle for more than an hour
	if me() != 401 {
		t.Fatal("idle session should expire")
	}

	tok = f.signUp("bob@example.test", goodPW).Value
	for i := 0; i < 5; i++ { // active every 59 minutes, but 5 hours is the cap
		f.clock.Advance(59 * time.Minute)
		if me() != 200 {
			t.Fatalf("step %d: session should still be valid", i)
		}
	}
	f.clock.Advance(10 * time.Minute)
	if me() != 401 {
		t.Fatal("absolute expiry must end an active session")
	}
	// The cookie carries the absolute expiry.
	c := f.do(call{path: "/signin", body: creds("bob@example.test", goodPW)})
	if got := sessionCookie(c).Expires; got.Sub(f.clock.Now()) != 5*time.Hour {
		t.Fatalf("cookie expiry %v", got)
	}
}

// M4.1: sign-out revokes the server-side session, not just the cookie.
func TestM41SignOutRevokesTheSession(t *testing.T) {
	f := newFixture(t)
	tok := f.signUp("ada@example.test", goodPW).Value
	other := f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)})
	otherTok := sessionCookie(other).Value
	w := f.do(call{path: "/signout", cookie: tok})
	code(t, w, 204)
	if c := sessionCookie(w); c == nil || c.MaxAge >= 0 || c.Value != "" {
		t.Fatalf("sign-out must clear the cookie: %+v", c)
	}
	// Replaying the old token fails; the user's other session survives.
	code(t, f.do(call{method: "GET", path: "/me", cookie: tok}), 401)
	code(t, f.do(call{method: "GET", path: "/me", cookie: otherTok}), 200)
	if _, ok := f.svc.Session("draft", "users1", "fe1", reqWithCookie("fe1", tok)); ok {
		t.Fatal("Session accepted a revoked token")
	}
}

func reqWithCookie(consumer, tok string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: auth.CookieName(consumer), Value: tok})
	return r
}

// M4.1: state-changing requests from another site are refused.
func TestM41CrossSitePostRefused(t *testing.T) {
	f := newFixture(t)
	f.signUp("ada@example.test", goodPW)
	for name, h := range map[string]map[string]string{
		"foreign origin":       {"Origin": "http://evil.test"},
		"same host other port": {"Origin": "http://apps.test:9999"},
		"null origin":          {"Origin": "null"},
		"fetch metadata":       {"Sec-Fetch-Site": "cross-site"},
		"same-site sibling":    {"Sec-Fetch-Site": "same-site"},
	} {
		for _, path := range []string{"/signin", "/signup", "/signout"} {
			w := f.do(call{path: path, body: creds("ada@example.test", goodPW), header: h})
			if w.Code != 403 {
				t.Errorf("%s %s: status %d, want 403", name, path, w.Code)
			}
			if sessionCookie(w) != nil {
				t.Errorf("%s %s: cookie set on a refused request", name, path)
			}
		}
	}
	// Same-origin browsers and non-browser clients still work.
	code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: map[string]string{"Origin": "http://apps.test", "Sec-Fetch-Site": "same-origin"}}), 200)
	code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)}), 200)
	// A sign-out from another site must not revoke the session.
	tok := sessionCookie(f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)})).Value
	code(t, f.do(call{path: "/signout", cookie: tok, header: map[string]string{"Origin": "http://evil.test"}}), 403)
	code(t, f.do(call{method: "GET", path: "/me", cookie: tok}), 200)
}

func TestM41CookieAttributes(t *testing.T) {
	f := newFixture(t)
	w := f.do(call{path: "/signup", body: creds("ada@example.test", goodPW)})
	c := sessionCookie(w)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/draft/web/" || c.Secure {
		t.Fatalf("plain http cookie: %+v", c)
	}
	if len(c.Value) < 40 {
		t.Fatalf("token too short: %d chars", len(c.Value))
	}
	w = f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: map[string]string{auth.HeaderScheme: "https", "Origin": "https://apps.test"}})
	code(t, w, 200)
	if c = sessionCookie(w); !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("https cookie: %+v", c)
	}
	// The mount header comes from Caddy; direct use falls back to the root.
	w = f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: map[string]string{auth.HeaderMount: ""}})
	if c = sessionCookie(w); c.Path != "/" {
		t.Fatalf("root mount cookie path %q", c.Path)
	}
	// Two tokens never repeat.
	a := sessionCookie(f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)})).Value
	b := sessionCookie(f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)})).Value
	if a == b {
		t.Fatal("repeated token")
	}
}

// M4.1: password hashes are argon2id, never returned, never logged; session
// tokens are stored hashed.
func TestM41HashesNeverReturnedOrLogged(t *testing.T) {
	f := newFixture(t)
	var bodies []string
	w := f.do(call{path: "/signup", body: creds("ada@example.test", goodPW)})
	bodies = append(bodies, w.Body.String())
	tok := sessionCookie(w).Value
	for _, c := range []call{
		{path: "/signin", body: creds("ada@example.test", goodPW)},
		{path: "/signin", body: creds("ada@example.test", badPW)},
		{path: "/signup", body: creds("ada@example.test", goodPW)},
		{path: "/signup", body: `{"email":"x"`},
		{method: "GET", path: "/me", cookie: tok},
	} {
		bodies = append(bodies, f.do(c).Body.String())
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.dir, "draft", "users1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM users`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Fatalf("stored hash %q is not an argon2id PHC string", hash)
	}
	rows, err := db.Query(`SELECT token_hash FROM sessions`)
	if err != nil {
		t.Fatal(err)
	}
	var tokenHashes []string
	for rows.Next() {
		var h string
		_ = rows.Scan(&h)
		tokenHashes = append(tokenHashes, h)
	}
	rows.Close()
	if len(tokenHashes) == 0 {
		t.Fatal("no sessions stored")
	}
	for _, h := range tokenHashes {
		if h == tok || strings.Contains(h, tok) {
			t.Fatal("session token stored in the clear")
		}
	}
	all := strings.Join(bodies, "\n") + "\n" + f.logs.String()
	for _, secret := range []string{hash, "$argon2", goodPW, badPW, tok, tokenHashes[0], hash[len(hash)-20:]} {
		if strings.Contains(all, secret) {
			t.Fatalf("secret %q appears in a response or log:\n%s", secret, all)
		}
	}
	if strings.Contains(strings.ToLower(all), "password_hash") {
		t.Fatalf("hash column named in output:\n%s", all)
	}
}

func TestM41PasswordHashing(t *testing.T) {
	p := auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1}
	h1, err := auth.HashPassword(goodPW, p)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := auth.HashPassword(goodPW, p)
	if h1 == h2 {
		t.Fatal("salt must differ per hash")
	}
	if !auth.VerifyPassword(goodPW, h1) || auth.VerifyPassword(badPW, h1) || auth.VerifyPassword(goodPW, "garbage") || auth.VerifyPassword(goodPW, "") {
		t.Fatal("verify")
	}
	// A hash made with other parameters still verifies: parameters live in the string.
	h3, _ := auth.HashPassword(goodPW, auth.Argon2Params{Memory: 2048, Time: 2, Threads: 2})
	if !auth.VerifyPassword(goodPW, h3) {
		t.Fatal("verify with embedded parameters")
	}
	d := auth.DefaultArgon2()
	if d.Memory < 19*1024 || d.Time < 1 || d.Threads < 1 {
		t.Fatalf("defaults %+v are below the OWASP minimum", d)
	}
}

// M4.1: roles come from the block config; the operator assigns them.
func TestM41RolesNoMagicAdmin(t *testing.T) {
	f := newFixture(t)
	first := f.do(call{path: "/signup", body: creds("first@example.test", goodPW)})
	id := decode(t, first).User.ID
	for _, r := range decode(t, first).User.Roles {
		if r == "admin" {
			t.Fatal("the first user is an admin by magic")
		}
	}
	if err := f.svc.SetRoles("draft", "users1", id, []string{"admin", "member"}); err != nil {
		t.Fatal(err)
	}
	w := f.do(call{method: "GET", path: "/me", cookie: sessionCookie(first).Value})
	if got := decode(t, w).User.Roles; strings.Join(got, ",") != "admin,member" {
		t.Fatalf("roles %v", got)
	}
	if err := f.svc.SetRoles("draft", "users1", id, []string{"root"}); err == nil {
		t.Fatal("a role that the block does not define was accepted")
	}
	// A role removed from the config stops being reported.
	g := graph()
	g.Resources[0].Spec = json.RawMessage(`{"provider":"email-password","roles":[{"id":"r2","name":"member"}]}`)
	if err := f.svc.Apply(g); err != nil {
		t.Fatal(err)
	}
	w = f.do(call{method: "GET", path: "/me", cookie: sessionCookie(first).Value})
	if got := decode(t, w).User.Roles; strings.Join(got, ",") != "member" {
		t.Fatalf("roles after config change %v", got)
	}
}

func TestM41ScopeIsPerUsersBlockAndDraftOnly(t *testing.T) {
	f := newFixture(t)
	tok := f.signUp("ada@example.test", goodPW).Value
	// fe2 is bound to users2: the same email is free there and the session is foreign.
	code(t, f.do(call{method: "GET", path: "/me", cookie: tok, consumer: "fe2"}), 401)
	code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), consumer: "fe2"}), 401)
	code(t, f.do(call{path: "/signup", body: creds("ada@example.test", goodPW), consumer: "fe2"}), 201)
	if _, ok := f.svc.Session("draft", "users2", "fe2", reqWithCookie("fe1", tok)); ok {
		t.Fatal("a session of one users block opened another")
	}
	// No identity edge: the auth endpoints do not exist for that consumer.
	code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), consumer: "fe-without-edge"}), 403)
	code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: map[string]string{auth.HeaderConsumer: ""}}), 403)
	// Prod stays off.
	w := f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: map[string]string{auth.HeaderEnvironment: "prod"}})
	code(t, w, 403)
	if _, ok := f.svc.Session("prod", "users1", "fe1", reqWithCookie("fe1", tok)); ok {
		t.Fatal("prod session")
	}
}

func TestM41InputValidation(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]call{
		"bad json":       {path: "/signup", body: `{`},
		"no email":       {path: "/signup", body: `{"password":"` + goodPW + `"}`},
		"bad email":      {path: "/signup", body: creds("not-an-email", goodPW)},
		"short password": {path: "/signup", body: creds("ada@example.test", "short")},
		"huge password":  {path: "/signup", body: creds("ada@example.test", strings.Repeat("p", 1000))},
		"unknown field":  {path: "/signup", body: `{"email":"ada@example.test","password":"` + goodPW + `","roles":["admin"]}`},
		"text/plain":     {path: "/signup", body: creds("ada@example.test", goodPW), header: map[string]string{"Content-Type": "text/plain"}},
	} {
		if w := f.do(c); w.Code != 400 && w.Code != 415 {
			t.Errorf("%s: status %d: %s", name, w.Code, w.Body)
		}
	}
	// Duplicate sign-up does not replace the account.
	f.signUp("ada@example.test", goodPW)
	code(t, f.do(call{path: "/signup", body: creds("ADA@example.test", badPW)}), 409)
	code(t, f.do(call{path: "/signin", body: creds("ada@example.test", goodPW)}), 200)
	// Methods and paths.
	code(t, f.do(call{method: "GET", path: "/signin"}), 405)
	code(t, f.do(call{method: "POST", path: "/me"}), 405)
	code(t, f.do(call{method: "GET", path: "/nope"}), 404)
	for _, w := range []*httptest.ResponseRecorder{f.do(call{method: "GET", path: "/me"}), f.do(call{path: "/signin", body: creds("a@b.test", badPW)})} {
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("Cache-Control %q", w.Header().Get("Cache-Control"))
		}
	}
}

// Sessions persist: a new Service over the same directory still knows them.
func TestM41SessionsSurviveRestart(t *testing.T) {
	f := newFixture(t)
	tok := f.signUp("ada@example.test", goodPW).Value
	f.svc.Close()
	svc, err := auth.New(auth.Config{Dir: f.dir, Now: f.clock.Now, Argon: auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if err := svc.Apply(graph()); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Session("draft", "users1", "fe1", reqWithCookie("fe1", tok)); !ok {
		t.Fatal("session lost across restart")
	}
}

func TestM41ConcurrentSignInIsRaceFree(t *testing.T) {
	f := newFixture(t)
	f.signUp("ada@example.test", goodPW)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), header: map[string]string{auth.HeaderClient: "192.0.2." + string(rune('1'+i))}})
				f.do(call{method: "GET", path: "/me"})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			_ = f.svc.Apply(graph())
		}
	}()
	wg.Wait()
}

// Review round 2, P1: two frontends bound to one users block do not share
// sessions. A sits at the root of its own domain (cookie Path=/), B under
// /draft/b/; a browser sends A's cookie to B too.
func TestM41FrontendsSharingAUsersBlockDoNotShareSessions(t *testing.T) {
	f := newFixture(t)
	root := map[string]string{auth.HeaderMount: ""}
	w := f.do(call{consumer: "fe3", path: "/signup", body: creds("ada@example.test", goodPW), header: root})
	code(t, w, 201)
	a := sessionCookie(w)
	if a.Path != "/" || a.Name != auth.CookieName("fe3") {
		t.Fatalf("A's cookie %+v", a)
	}
	if auth.CookieName("fe3") == auth.CookieName("fe1") {
		t.Fatal("two frontends share a cookie name")
	}
	aCookie := &http.Cookie{Name: a.Name, Value: a.Value}
	code(t, f.do(call{consumer: "fe3", method: "GET", path: "/me", extra: []*http.Cookie{aCookie}, header: root}), 200)

	// A's cookie does not sign B in, over auth or over the Data API's resolver.
	code(t, f.do(call{method: "GET", path: "/me", extra: []*http.Cookie{aCookie}}), 401)
	if _, ok := f.svc.Session("draft", "users1", "fe1", reqWithCookies(aCookie)); ok {
		t.Fatal("A's session authenticated B")
	}
	if _, ok := f.svc.Session("draft", "users1", "fe3", reqWithCookies(aCookie)); !ok {
		t.Fatal("A's session does not authenticate A")
	}

	// B signs in on its own, sends both cookies, and signing out leaves B signed out.
	w = f.do(call{path: "/signin", body: creds("ada@example.test", goodPW), extra: []*http.Cookie{aCookie}})
	code(t, w, 200)
	b := sessionCookie(w)
	bCookie := &http.Cookie{Name: b.Name, Value: b.Value}
	both := []*http.Cookie{aCookie, bCookie}
	code(t, f.do(call{method: "GET", path: "/me", extra: both}), 200)
	w = f.do(call{path: "/signout", extra: both})
	code(t, w, 204)
	if c := sessionCookie(w); c == nil || c.Name != auth.CookieName("fe1") || c.MaxAge >= 0 {
		t.Fatalf("B's sign-out must clear B's cookie only: %+v", c)
	}
	code(t, f.do(call{method: "GET", path: "/me", extra: both}), 401)
	// B's sign-out does not sign A out.
	code(t, f.do(call{consumer: "fe3", method: "GET", path: "/me", extra: both, header: root}), 200)

	// A token under another frontend's cookie name is refused: the session
	// itself belongs to the frontend that issued it.
	forged := &http.Cookie{Name: auth.CookieName("fe1"), Value: a.Value}
	code(t, f.do(call{method: "GET", path: "/me", extra: []*http.Cookie{forged}}), 401)
	if _, ok := f.svc.Session("draft", "users1", "fe1", reqWithCookies(forged)); ok {
		t.Fatal("a same-name cookie carrying another frontend's session was accepted")
	}
}

func reqWithCookies(cs ...*http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range cs {
		r.AddCookie(c)
	}
	return r
}
