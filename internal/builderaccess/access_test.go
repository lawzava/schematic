package builderaccess

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
)

const editor = "https://editor.example"
const preview = "https://preview.example"

func open(t *testing.T, dir string) *Service {
	t.Helper()
	s, err := Open(Config{DataDir: dir, EditorOrigin: editor, PreviewOrigin: preview})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func check(t *testing.T, w *httptest.ResponseRecorder, code int) *httptest.ResponseRecorder {
	t.Helper()
	if w.Code != code {
		t.Fatalf("status %d, want %d", w.Code, code)
	}
	return w
}

func cookie(t *testing.T, w *httptest.ResponseRecorder, kind string) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-schematic-"+kind {
			if !c.Secure || !c.HttpOnly || c.Domain != "" || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.MaxAge <= 0 {
				t.Fatal("unsafe cookie")
			}
			return c
		}
	}
	t.Fatal("missing cookie", kind)
	return nil
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// Model a verified ES256 authenticator with a none attestation. Exercise the
// library's real parsing, verification and credential persistence on both paths.
func response(t *testing.T, w *httptest.ResponseRecorder, key *ecdsa.PrivateKey, registration, verified bool, origin string) string {
	t.Helper()
	var options struct {
		PublicKey struct {
			Challenge, UserVerification string
			AuthenticatorSelection      struct{ UserVerification, ResidentKey string }
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &options); err != nil {
		t.Fatal(err)
	}
	o := options.PublicKey
	if registration {
		if o.AuthenticatorSelection.UserVerification != "required" || o.AuthenticatorSelection.ResidentKey != "required" {
			t.Fatal("weak registration options")
		}
	} else if o.UserVerification != "required" {
		t.Fatal("weak assertion options")
	}
	typ := "webauthn.get"
	if registration {
		typ = "webauthn.create"
	}
	client, err := json.Marshal(map[string]string{"type": typ, "challenge": o.Challenge, "origin": origin})
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	out := map[string]string{"clientDataJSON": b64(client)}
	rp := sha256.Sum256([]byte("editor.example"))
	flags := byte(1)
	if verified {
		flags |= 4
	}
	if registration {
		flags |= 64
	}
	data := append(rp[:], flags, 0, 0, 0, 0)
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(pub)
	if registration {
		enc, err := webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: pub[1:33], -3: pub[33:]})
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, make([]byte, 16)...)
		data = append(data, 0, 32)
		data = append(data, id[:]...)
		data = append(data, enc...)
		att, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": data})
		if err != nil {
			t.Fatal(err)
		}
		out["attestationObject"] = b64(att)
	} else {
		out["authenticatorData"] = b64(data)
		hash := sha256.Sum256(client)
		digest := sha256.Sum256(append(data, hash[:]...))
		sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		out["signature"] = b64(sig)
	}
	body, err := json.Marshal(map[string]any{"id": b64(id[:]), "rawId": b64(id[:]), "type": "public-key", "response": out})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

const register = editor + "/api/access/register/"
const login = editor + "/api/access/login/"
const sessionURL = editor + "/api/access/session"

func checkSignedOut(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	check(t, w, http.StatusOK)
	if w.Header().Get("X-Schematic-Access") != "signed-out" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("expected an explicit, uncached signed-out state")
	}
}

func enroll(t *testing.T, s *Service, key *ecdsa.PrivateKey, invite string, parent ...*http.Cookie) *http.Cookie {
	t.Helper()
	h := s.Editor(next)
	begin := check(t, request(h, "POST", register+"begin", `{"invite":"`+invite+`"}`, parent...), 200)
	body := response(t, begin, key, true, true, editor)
	args := append(parent, cookie(t, begin, "ceremony"))
	finish := check(t, request(h, "POST", register+"finish", body, args...), 204)
	check(t, request(h, "POST", register+"finish", body, args...), 401)
	return cookie(t, finish, "builder")
}

func TestEnrollmentLoginRecovery(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	h := s.Editor(next)
	invite, err := Invite(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, second := newKey(t), newKey(t)
	body := `{"invite":"` + invite + `"}`
	begin := check(t, request(h, "POST", register+"begin", body), 200)
	check(t, request(h, "POST", register+"finish", response(t, begin, first, true, false, editor), cookie(t, begin, "ceremony")), 401)
	old := enroll(t, s, first, invite)
	if _, err := Invite(dir); err == nil {
		t.Fatal("overwrote active builder")
	}
	check(t, request(h, "POST", register+"begin", body), 401)
	check(t, request(h, "POST", register+"begin", body, old), 401)
	active := enroll(t, s, second, "", old)
	checkSignedOut(t, request(h, "GET", sessionURL, "", old))
	check(t, request(h, "GET", sessionURL, "", active), 204)
	s = open(t, dir)
	h = s.Editor(next)
	checkSignedOut(t, request(h, "GET", sessionURL, "", active))
	for _, key := range []*ecdsa.PrivateKey{first, second} {
		for _, tc := range []struct {
			verified bool
			origin   string
			status   int
		}{{false, editor, 401}, {true, preview, 401}, {true, editor, 204}} {
			begin := check(t, request(h, "POST", login+"begin", "{}"), 200)
			finish := check(t, request(h, "POST", login+"finish", response(t, begin, key, false, tc.verified, tc.origin), cookie(t, begin, "ceremony")), tc.status)
			if tc.status == 204 {
				active = cookie(t, finish, "builder")
			}
		}
	}
	begin = check(t, request(h, "POST", login+"begin", "{}"), 200)
	p := previewSession(t, s, active)
	start := check(t, request(s.Preview(next), "GET", preview+"/draft/", ""), 303)
	grant := check(t, request(h, "GET", start.Header().Get("Location"), "", active), 303)
	stale, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := Recover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.save(stale) {
		t.Fatal("stale update restored old credentials")
	}
	check(t, request(s.Preview(next), "GET", grant.Header().Get("Location"), "", cookie(t, start, "request")), 401)
	checkSignedOut(t, request(h, "GET", sessionURL, "", active))
	check(t, request(s.Preview(next), "POST", preview+"/draft/", "", p), 401)
	check(t, request(h, "POST", login+"finish", response(t, begin, first, false, true, editor), cookie(t, begin, "ceremony")), 401)
	check(t, request(h, "POST", login+"begin", "{}"), 401)
	s = open(t, dir)
	enroll(t, s, newKey(t), fresh)
	begin = check(t, request(s.Editor(next), "POST", login+"begin", "{}"), 200)
	check(t, request(s.Editor(next), "POST", login+"finish", response(t, begin, first, false, true, editor), cookie(t, begin, "ceremony")), 401)
}

func previewSession(t *testing.T, s *Service, active *http.Cookie) *http.Cookie {
	t.Helper()
	target := preview + "/draft/x/?a=b"
	h := s.Preview(next)
	start := check(t, request(h, "GET", target, ""), 303)
	req := cookie(t, start, "request")
	auth := check(t, request(s.Editor(next), "GET", start.Header().Get("Location"), "", active), 303)
	callback := auth.Header().Get("Location")
	check(t, request(h, "GET", callback, ""), 401)
	end := check(t, request(h, "GET", callback, "", req), 303)
	if end.Header().Get("Location") != target {
		t.Fatal("wrong preview destination")
	}
	check(t, request(h, "GET", callback, "", req), 401)
	return cookie(t, end, "preview")
}

func TestBoundariesAndExpiry(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	h := s.Editor(next)
	invite, err := Invite(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := newKey(t)
	active := enroll(t, s, key, invite)
	p := previewSession(t, s, active)
	checkSignedOut(t, request(h, "GET", sessionURL, "", p))
	check(t, request(h, "GET", editor+"/mcp", "", active), 401)
	check(t, request(s.Preview(next), "POST", preview+"/app", "", active), 401)
	app := s.Preview(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "app=ok" {
			t.Fatal("reserved cookies reached app")
		}
		w.WriteHeader(204)
	}))
	check(t, request(app, "GET", preview+"/app", "", active, p, &http.Cookie{Name: "app", Value: "ok"}), 204)
	begin := check(t, request(h, "POST", register+"begin", "{}", active), 200)
	check(t, request(h, "POST", editor+"/api/access/logout", "", active), 204)
	check(t, request(h, "POST", register+"finish", response(t, begin, newKey(t), true, true, editor), active, cookie(t, begin, "ceremony")), 401)
	check(t, request(app, "POST", preview+"/app", "", p), 401)
	begin = check(t, request(h, "POST", login+"begin", "{}"), 200)
	now := time.Now()
	s.now = func() time.Time { return now.Add(2 * time.Minute) }
	check(t, request(h, "POST", login+"finish", response(t, begin, key, false, true, editor), cookie(t, begin, "ceremony")), 401)
	s.now = time.Now
	begin = check(t, request(h, "POST", login+"begin", "{}"), 200)
	active = cookie(t, check(t, request(h, "POST", login+"finish", response(t, begin, key, false, true, editor), cookie(t, begin, "ceremony")), 204), "builder")
	start := check(t, request(app, "GET", preview+"/app", ""), 303)
	auth := check(t, request(h, "GET", start.Header().Get("Location"), "", active), 303)
	s.now = func() time.Time { return time.Now().Add(30 * time.Second) }
	check(t, request(app, "GET", auth.Header().Get("Location"), "", cookie(t, start, "request")), 401)
	s.now = func() time.Time { return time.Now().Add(12 * time.Hour) }
	checkSignedOut(t, request(h, "GET", sessionURL, "", active))
}

func TestPublicRoutesAndAgent(t *testing.T) {
	s := open(t, t.TempDir())
	h := s.Editor(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Fatal("forwarded bearer")
		}
		w.WriteHeader(204)
	}))
	for _, path := range []string{"/", "/index.html", "/main.wasm", "/wasm.js", "/api/health", "/api/ready"} {
		check(t, request(h, "GET", editor+path, ""), 204)
		check(t, request(h, "POST", editor+path, ""), 401)
	}
	check(t, request(h, "GET", editor+"/favicon.ico", ""), 204)
	for _, path := range []string{"/api/health?x", "/api/ready/", "/api/%68ealth", "/api/model", "/api/feedback", "/x", "/main.wasm.gz", "/mcp", "/favicon.ico?x"} {
		check(t, request(h, "GET", editor+path, ""), 401)
	}
	check(t, request(h, "GET", preview+"/", ""), 403)
	check(t, request(h, "POST", register+"begin?invite=x", "{}"), 400)
	token := rand.Text()
	call := func(path string, headers http.Header, status int) {
		t.Helper()
		r := httptest.NewRequest("POST", editor+path, nil)
		r.Header = headers
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		check(t, w, status)
	}
	bearer := http.Header{"Authorization": {"Bearer " + token}}
	call("/mcp", bearer, 401)
	s.mcp = sha256.Sum256([]byte(token))
	call("/mcp", bearer, 204)
	call("/mcp", http.Header{"Authorization": {"Bearer " + token, "Bearer " + token}}, 401)
	call("/api/model", bearer, 401)
	call("/mcp", http.Header{"Authorization": {"Basic " + token}}, 401)
	call("/api/access/logout", http.Header{"Origin": {preview}}, 403)
}

func TestOrigins(t *testing.T) {
	for _, bad := range []string{"http://editor.example", "https://" + net.IPv4zero.String(), "https://_invalid.example", "https://user@editor.example", "https://editor.example/", "https://editor.example:0", "https://example", "https://editor.example?q"} {
		if _, err := origin(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if s, err := Open(Config{DataDir: t.TempDir(), EditorOrigin: editor, PreviewOrigin: editor + ":8443"}); err == nil {
		s.Close()
		t.Fatal("cookies shared across ports")
	}
	s, err := Open(Config{DataDir: t.TempDir(), EditorOrigin: "http://localhost:8000", PreviewOrigin: "http://preview.localhost:8001"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestConcurrentFirstEnrollment(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	invite, err := Invite(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Editor(next)
	start := make(chan struct{})
	results := make(chan int, 2)
	for range 2 {
		begin := check(t, request(h, "POST", register+"begin", `{"invite":"`+invite+`"}`), 200)
		body := response(t, begin, newKey(t), true, true, editor)
		id := cookie(t, begin, "ceremony")
		go func() {
			<-start
			results <- request(h, "POST", register+"finish", body, id).Code
		}()
	}
	close(start)
	a, b := <-results, <-results
	if !(a == 204 && b == 401 || a == 401 && b == 204) {
		t.Fatalf("expected one enrollment: %d %d", a, b)
	}
}

func TestChallengeLimit(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	invite, err := Invite(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Editor(next)
	begin := func() *httptest.ResponseRecorder {
		return request(h, "POST", register+"begin", `{"invite":"`+invite+`"}`)
	}
	first := cookie(t, check(t, begin(), 200), "ceremony")
	now := time.Now().Add(time.Second)
	s.now = func() time.Time { return now }
	for range 127 {
		check(t, begin(), 200)
	}
	fresh := check(t, begin(), 200)
	if _, ok := s.pending[first.Value]; ok || len(s.pending) != 128 {
		t.Fatal("expected the earliest challenge to be replaced at capacity")
	}
	key := newKey(t)
	check(t, request(h, "POST", register+"finish", response(t, fresh, key, true, true, editor), cookie(t, fresh, "ceremony")), 204)
	now = now.Add(2 * time.Minute)
	check(t, request(h, "POST", login+"begin", "{}"), 200)
	if len(s.pending) != 1 {
		t.Fatal("expired challenges retained")
	}
}

func TestSessionLimit(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	invite, err := Invite(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := newKey(t)
	old := enroll(t, s, key, invite)
	h := s.Editor(next)
	for i := 1; i < maxSessions; i++ {
		s.sessions[fmt.Sprint(i)] = s.sessions[old.Value]
	}
	v := s.sessions[old.Value]
	v.expires = time.Now().Add(time.Minute)
	s.sessions[old.Value] = v
	loginOnce := func(status int) *httptest.ResponseRecorder {
		begin := check(t, request(h, "POST", login+"begin", "{}"), 200)
		return check(t, request(h, "POST", login+"finish", response(t, begin, key, false, true, editor), cookie(t, begin, "ceremony")), status)
	}
	if _, err := s.db.Exec("CREATE TRIGGER skip_save BEFORE UPDATE ON builder BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	loginOnce(401)
	check(t, request(h, "GET", sessionURL, "", old), 204)
	if _, err := s.db.Exec("DROP TRIGGER skip_save"); err != nil {
		t.Fatal(err)
	}
	fresh := cookie(t, loginOnce(204), "builder")
	check(t, request(h, "GET", sessionURL, "", fresh), 204)
	checkSignedOut(t, request(h, "GET", sessionURL, "", old))
	if len(s.sessions) != maxSessions {
		t.Fatal("session bound not maintained")
	}
}

func TestPreviewLimits(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	invite, err := Invite(dir)
	if err != nil {
		t.Fatal(err)
	}
	active := enroll(t, s, newKey(t), invite)
	app := s.Preview(next)
	start := check(t, request(app, "GET", preview+"/draft/", ""), 303)
	auth := check(t, request(s.Editor(next), "GET", start.Header().Get("Location"), "", active), 303)
	later := time.Now().Add(time.Hour)
	for i := range maxPending {
		if i > 0 {
			s.grants[fmt.Sprint(i)] = permit{expires: later}
		}
		s.previews[fmt.Sprint(i)] = permit{parent: active.Value, expires: later}
	}
	s.grants["1"] = permit{expires: later.Add(-time.Minute)}
	s.previews["1"] = permit{parent: active.Value, expires: later.Add(-time.Minute)}
	s.previews["2"] = s.previews["1"] // break an expiry tie by key
	fresh := check(t, request(app, "GET", preview+"/new/", ""), 303)
	if _, ok := s.grants["1"]; ok || len(s.grants) != maxPending {
		t.Fatal("expected earliest unauthorised request to be replaced")
	}
	end := check(t, request(app, "GET", auth.Header().Get("Location"), "", cookie(t, start, "request")), 303)
	check(t, request(app, "GET", preview+"/draft/", "", cookie(t, end, "preview")), 204)
	if _, ok := s.previews["1"]; ok || len(s.previews) != maxPending {
		t.Fatal("expected earliest preview to be replaced")
	}
	auth = check(t, request(s.Editor(next), "GET", fresh.Header().Get("Location"), "", active), 303)
	check(t, request(app, "GET", auth.Header().Get("Location"), "", cookie(t, fresh, "request")), 303)
}

func TestCookieLifetime(t *testing.T) {
	s := open(t, t.TempDir())
	for ttl, want := range map[time.Duration]int{-time.Second: -1, 0: -1, time.Nanosecond: 1, 2 * time.Second: 2} {
		w := httptest.NewRecorder()
		writeCookie(w, s.preview, "preview", "value", ttl)
		if got := w.Result().Cookies()[0].MaxAge; got != want {
			t.Errorf("ttl %v: MaxAge = %d, want %d", ttl, got, want)
		}
	}
}

var next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })

func request(h http.Handler, method, target, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if method == "POST" {
		r.Header.Set("Origin", editor)
		r.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestInvitation(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	begin := func(code string) int {
		return request(s.Editor(next), "POST", editor+"/api/access/register/begin", `{"invite":"`+code+`"}`).Code
	}
	if begin("") != 401 {
		t.Fatal("uninvited claim")
	}
	first, err := Invite(dir)
	if err != nil || begin(first) != 200 {
		t.Fatal("invite not recognized", err)
	}
	second, err := Invite(dir)
	if err != nil || begin(first) != 401 || begin(second) != 200 {
		t.Fatal("invite rotation", err)
	}
	s = open(t, dir)
	if begin(second) != 200 {
		t.Fatal("invite did not persist")
	}
	s.now = func() time.Time { return time.Now().Add(15 * time.Minute) }
	if begin(second) != 401 {
		t.Fatal("expired invite accepted")
	}
}
