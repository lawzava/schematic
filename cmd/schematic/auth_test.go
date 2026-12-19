package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

const (
	m41AdaPW = "pw-" + "ada-e2e-secret"
	m41BobPW = "pw-" + "bob-e2e-secret"
)

const notesTable = `{"id":"t-notes","name":"notes","columns":[
	{"id":"c-id","name":"id","type":"integer","primary":true},
	{"id":"c-body","name":"body","type":"text","nullable":true},
	{"id":"c-owner","name":"owner_id","type":"text","nullable":true,"ref":"users.user"}],
	"access":{"read":"owner","write":"owner"}}`

// browser is a client with its own cookie jar, like one browser profile.
type browser struct {
	t   *testing.T
	c   *http.Client
	log []string // an HTTP transcript
}

func newBrowser(t *testing.T) *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, c: &http.Client{Jar: jar, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true}}}
}

func (b *browser) do(method, target, body string, header ...string) (int, string, http.Header) {
	b.t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	line := method + " " + target
	if body != "" {
		line += "  " + redact(body)
	}
	cookies := ""
	for _, v := range resp.Header.Values("Set-Cookie") {
		cookies += "  Set-Cookie: " + redactCookie(v)
	}
	b.log = append(b.log, line+"\n  -> "+resp.Status+"  "+strings.TrimSpace(string(raw))+cookies)
	return resp.StatusCode, string(raw), resp.Header
}

func redact(body string) string {
	var m map[string]any
	if json.Unmarshal([]byte(body), &m) == nil {
		if _, ok := m["password"]; ok {
			m["password"] = "***"
		}
		out, _ := json.Marshal(m)
		return string(out)
	}
	return body
}

func redactCookie(v string) string {
	name, rest, _ := strings.Cut(v, ";")
	n, val, _ := strings.Cut(name, "=")
	if val != "" {
		val = val[:min(6, len(val))] + "..."
	}
	return n + "=" + val + ";" + rest
}

// M4.1: sign-up, sign-in, own rows and sign-out through the Caddy route of a
// frontend that is connected to a users block and to data.
func TestM41AuthAndOwnerRowsThroughCaddy(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>notes</h1>")
	res := e.apply(
		model.NodeAdd{ID: "01J00000000000000000000001", Kind: "users", Slug: "users", Config: json.RawMessage(`{"roles":[{"id":"r-admin","name":"admin"}]}`)},
		model.NodeAdd{ID: "01J00000000000000000000002", Kind: "data", Slug: "shop", Config: tablesConfig(notesTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
		model.NodeAdd{Kind: "frontend", Slug: "plain", Config: frontendConfig(art)},
		// A users ref needs its identity edge by the end of the change (issue 96).
		model.EdgeConnect{From: "01J00000000000000000000002", FromPort: "identity", To: "01J00000000000000000000001", ToPort: "identity", Config: json.RawMessage(`{}`)},
	)
	users, data, web, plain := res.IDs[0], res.IDs[1], res.IDs[2], res.IDs[3]
	e.apply(
		model.EdgeConnect{From: web, FromPort: "identity", To: users, ToPort: "identity", Config: json.RawMessage(`{}`)},
		model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)},
		model.EdgeConnect{From: plain, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)},
	)
	e.waitFor("applied", 10*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == 2 && len(e.columns("notes")) == 3
	})

	auth, data1 := e.apps+"/draft/web/auth", e.apps+"/draft/web/data/tables/notes"
	ada, bob := newBrowser(t), newBrowser(t)
	t.Cleanup(func() {
		if t.Failed() || testing.Verbose() {
			t.Log("HTTP transcript (ada):\n" + strings.Join(ada.log, "\n"))
		}
	})

	// Before signing in: no session, no rows.
	if code, _, _ := ada.do("GET", auth+"/me", ""); code != 401 {
		t.Fatalf("me before sign-in = %d", code)
	}
	if code, _, _ := ada.do("GET", data1, ""); code != 401 {
		t.Fatalf("owner-rule read without a session = %d", code)
	}
	// Sign up. The cookie is HttpOnly, SameSite=Lax and scoped to the frontend.
	code, body, h := ada.do("POST", auth+"/signup", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`)
	if code != 201 || strings.Contains(body, "argon2") || strings.Contains(body, "password") {
		t.Fatalf("sign-up = %d %s", code, body)
	}
	cookie := h.Get("Set-Cookie")
	for _, want := range []string{"schematic_session_", "HttpOnly", "SameSite=Lax", "Path=/draft/web/"} {
		if !strings.Contains(cookie, want) {
			t.Fatalf("Set-Cookie %q lacks %q", cookie, want)
		}
	}
	if strings.Contains(cookie, "Secure") {
		t.Fatalf("plain HTTP cookie is Secure: %q", cookie)
	}
	var me struct{ User struct{ ID, Email string } }
	if code, body, _ = ada.do("GET", auth+"/me", ""); code != 200 || json.Unmarshal([]byte(body), &me) != nil || me.User.Email != "ada@example.test" {
		t.Fatalf("me = %d %s", code, body)
	}

	// Own rows only.
	for _, note := range []string{"first", "second"} {
		if code, body, _ = ada.do("POST", data1, `{"body":"`+note+`"}`); code != 201 || !strings.Contains(body, me.User.ID) {
			t.Fatalf("ada create = %d %s", code, body)
		}
	}
	if code, body, _ = bob.do("POST", auth+"/signup", `{"email":"bob@example.test","password":"`+m41BobPW+`"}`); code != 201 {
		t.Fatalf("bob sign-up = %d %s", code, body)
	}
	if code, _, _ = bob.do("POST", data1, `{"body":"bob's"}`); code != 201 {
		t.Fatalf("bob create = %d", code)
	}
	var list struct{ Rows []map[string]any }
	if code, body, _ = ada.do("GET", data1, ""); code != 200 || json.Unmarshal([]byte(body), &list) != nil || len(list.Rows) != 2 {
		t.Fatalf("ada list = %d %s", code, body)
	}
	if code, body, _ = bob.do("GET", data1, ""); code != 200 || !strings.Contains(body, "bob's") || strings.Contains(body, "first") {
		t.Fatalf("bob list = %d %s", code, body)
	}
	// Bob's row is not Ada's to read, change or delete.
	bobRow := e.apps + "/draft/web/data/tables/notes/3"
	for _, m := range []string{"GET", "PATCH", "DELETE"} {
		body := ""
		if m == "PATCH" {
			body = `{"body":"mine now"}`
		}
		if code, _, _ = ada.do(m, bobRow, body); code != 404 {
			t.Fatalf("ada %s bob's row = %d, want 404", m, code)
		}
	}
	// A page on another origin cannot write with Ada's cookie.
	if code, _, _ = ada.do("POST", data1, `{"body":"csrf"}`, "Origin", "http://evil.test"); code != 403 {
		t.Fatalf("cross-site write = %d, want 403", code)
	}
	if code, _, _ = ada.do("POST", auth+"/signout", "", "Origin", "http://evil.test"); code != 403 {
		t.Fatalf("cross-site sign-out = %d, want 403", code)
	}
	if code, _, _ = ada.do("POST", data1, `{"body":"same origin"}`, "Origin", e.apps); code != 201 {
		t.Fatalf("same-origin write = %d, want 201", code)
	}

	// The cookie is scoped to the frontend: a frontend without an identity edge
	// has no auth routes, and its Data API denies user rules.
	if code, _, _ = ada.do("GET", e.apps+"/draft/plain/auth/me", ""); code != 404 {
		t.Fatalf("auth route on a frontend without an identity edge = %d, want 404", code)
	}
	if code, _, _ = ada.do("GET", e.apps+"/draft/plain/data/tables/notes", ""); code != 403 {
		t.Fatalf("plain frontend owner read = %d, want 403", code)
	}

	// Wrong password and unknown email look alike.
	wrong := newBrowser(t)
	c1, b1, _ := wrong.do("POST", auth+"/signin", `{"email":"ada@example.test","password":"`+m41BobPW+`"}`)
	c2, b2, _ := wrong.do("POST", auth+"/signin", `{"email":"nobody@example.test","password":"`+m41BobPW+`"}`)
	if c1 != 401 || c2 != 401 || b1 != b2 {
		t.Fatalf("wrong password %d %s vs unknown email %d %s", c1, b1, c2, b2)
	}

	// Sign out revokes; sign in again works; nothing leaked a hash.
	if code, _, _ = ada.do("POST", auth+"/signout", ""); code != 204 {
		t.Fatalf("sign-out = %d", code)
	}
	if code, _, _ = ada.do("GET", data1, ""); code != 401 {
		t.Fatalf("read after sign-out = %d", code)
	}
	if code, _, _ = ada.do("POST", auth+"/signin", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`); code != 200 {
		t.Fatalf("sign-in = %d", code)
	}
	if code, body, _ = ada.do("GET", data1, ""); code != 200 || json.Unmarshal([]byte(body), &list) != nil || len(list.Rows) != 3 {
		t.Fatalf("ada list after sign-in = %d %s", code, body)
	}
	for _, line := range ada.log {
		if strings.Contains(line, "argon2") || strings.Contains(line, m41AdaPW) {
			t.Fatalf("secret in transcript:\n%s", line)
		}
	}

	// Storage: one file per environment and users block, private to the binary.
	path := filepath.Join(e.dir, authDir, "draft", users+".sqlite")
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("users database %s: %v %v", path, st, err)
	}
}
