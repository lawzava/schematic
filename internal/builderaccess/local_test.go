package builderaccess

import (
	"crypto/rand"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const localEditor = "http://localhost:8080"
const localPreview = "http://preview.localhost:8081"
const localSessionURL = localEditor + "/api/access/session"

func localConfig(dir string) Config {
	return Config{DataDir: dir, EditorOrigin: localEditor, PreviewOrigin: localPreview, Local: true}
}

func openLocal(t *testing.T, cfg Config) *Service {
	t.Helper()
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func rejectLocal(t *testing.T, cfg Config) {
	t.Helper()
	if s, err := Open(cfg); err == nil {
		s.Close()
		t.Fatal("admitted protected installation")
	}
}

func TestLocalLinkedParent(t *testing.T) {
	parent := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	cfg := localConfig(filepath.Join(link, "new", "data"))
	openLocal(t, cfg).Close()
	openLocal(t, localConfig(filepath.Join(parent, "new", "data"))).Close()
	if err := os.Symlink(cfg.DataDir, filepath.Join(parent, "alias")); err != nil {
		t.Fatal(err)
	}
	rejectLocal(t, localConfig(filepath.Join(parent, "alias")))
	if _, err := Invite(cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	rejectLocal(t, cfg)
}

func TestLocalIncompleteSetup(t *testing.T) {
	cfg := localConfig(t.TempDir())
	dir := filepath.Join(cfg.DataDir, "builder-access")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "access.sqlite"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(cfg); err == nil {
		s.Close()
		t.Fatal("opened incomplete local database")
	} else if !strings.Contains(err.Error(), "local workspace") {
		t.Fatalf("no local workspace guidance: %v", err)
	}
}

func TestLocalOwnership(t *testing.T) {
	cfg := localConfig(filepath.Join(t.TempDir(), "fresh"))
	openLocal(t, cfg).Close()
	openLocal(t, cfg).Close()
	server := cfg
	server.Local = false
	if s, err := Open(server); err == nil {
		s.Close()
		t.Fatal("configured launch converted a local workspace without an invite")
	}
	openLocal(t, cfg).Close()
	if _, err := Invite(cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	openLocal(t, server).Close()
	rejectLocal(t, cfg)

	legacy := t.TempDir()
	if err := os.Mkdir(filepath.Join(legacy, "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	rejectLocal(t, localConfig(legacy))
	if _, err := os.Stat(filepath.Join(legacy, "builder-access")); !os.IsNotExist(err) {
		t.Error("changed legacy data")
	}

	cfg = localConfig(t.TempDir())
	open(t, cfg.DataDir).Close()
	rejectLocal(t, cfg)
	code, err := Invite(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	rejectLocal(t, cfg)
	s := open(t, cfg.DataDir)
	active := enroll(t, s, newKey(t), code)
	rejectLocal(t, cfg)
	check(t, request(s.Editor(next), "GET", editor+"/api/model", "", active), 204)
	g, err := NewGuestConfig(rand.Text()+rand.Text(), operatorOrigin, editor, preview)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	guest, err := Open(Config{DataDir: dir, EditorOrigin: editor, PreviewOrigin: preview, Guest: g})
	if err != nil {
		t.Fatal(err)
	}
	guest.Close()
	rejectLocal(t, localConfig(dir))
}

func localRequest(method, target string, cookies ...*http.Cookie) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = "127.0.0.1:31000"
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

func serveLocal(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func localCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.HttpOnly && c.Domain == "" && c.SameSite == http.SameSiteLaxMode && c.Value != "" {
			return c
		}
	}
	t.Fatal("missing or unsafe cookie")
	return nil
}

func TestLocalAccess(t *testing.T) {
	cfg := localConfig(t.TempDir())
	token := rand.Text()
	cfg.MCPDigest = sha256.Sum256([]byte(token))
	s := openLocal(t, cfg)
	h := s.Editor(next)
	const data = localEditor + "/api/model"
	check(t, serveLocal(h, localRequest("GET", data)), 401)
	w := check(t, serveLocal(h, localRequest("GET", localSessionURL)), 204)
	if w.Header().Get("X-Schematic-Access") != "local" {
		t.Fatal("missing mode")
	}
	active := localCookie(t, w)
	navigation := localRequest("GET", localSessionURL)
	navigation.Header.Set("Sec-Fetch-Mode", "navigate")
	check(t, serveLocal(h, navigation), 403)
	repeat := localRequest("GET", localSessionURL, active)
	repeat.Header.Set("Sec-Fetch-Mode", "cors")
	repeat.Header.Set("Origin", localEditor)
	if len(check(t, serveLocal(h, repeat), 204).Result().Cookies()) != 0 {
		t.Fatal("replaced existing session")
	}
	check(t, serveLocal(h, localRequest("GET", data, active)), 204)
	for _, target := range []string{localSessionURL, data} {
		for name, mutate := range map[string]func(*http.Request){
			"host":           func(r *http.Request) { r.Host = "other.example" },
			"peer":           func(r *http.Request) { r.RemoteAddr = "192.0.2.1:80" },
			"invalid peer":   func(r *http.Request) { r.RemoteAddr = "localhost:80" },
			"site":           func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
			"cross":          func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			"absent":         func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") },
			"duplicate site": func(r *http.Request) { r.Header.Add("Sec-Fetch-Site", "same-origin") },
			"port":           func(r *http.Request) { r.Header.Set("Origin", "http://localhost:9000") },
			"sibling":        func(r *http.Request) { r.Header.Set("Origin", localPreview) },
			"duplicate":      func(r *http.Request) { r.Header["Origin"] = []string{localEditor, localEditor} },
			"proxy":          func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "localhost") },
			"proxy user":     func(r *http.Request) { r.Header.Set("X-Proxy-User", "browser") },
			"forwarded":      func(r *http.Request) { r.Header.Set("Forwarded", "") },
			"via":            func(r *http.Request) { r.Header.Set("Via", "proxy") },
		} {
			r := localRequest("GET", target, active)
			mutate(r)
			w := serveLocal(h, r)
			if w.Code != 403 || len(w.Result().Cookies()) != 0 {
				t.Errorf("%s %s: %d", target, name, w.Code)
			}
		}
	}
	r := localRequest("POST", data, active)
	check(t, serveLocal(h, r), 403)
	r.Header.Set("Origin", localEditor)
	check(t, serveLocal(h, r), 204)
	for _, p := range []string{"register/begin", "register/finish", "login/begin", "login/finish", "logout"} {
		r := localRequest("POST", localEditor+"/api/access/"+p, active)
		r.Header.Set("Origin", localEditor)
		check(t, serveLocal(h, r), 403)
	}
	for _, p := range []string{"/mcp", "/mcp/", "//mcp", "/m%63p", "/x/../mcp"} {
		r := localRequest("GET", localEditor+p, active)
		check(t, serveLocal(h, r), 401)
		r.Header.Set("Authorization", "Bearer "+token)
		if p != "/mcp" {
			check(t, serveLocal(h, r), 401)
		}
	}
	r = localRequest("POST", localEditor+"/mcp")
	r.Header.Del("Sec-Fetch-Site")
	r.Header.Set("Authorization", "Bearer "+token)
	check(t, serveLocal(h, r), 204)
	s.Close()
	check(t, serveLocal(openLocal(t, cfg).Editor(next), localRequest("GET", data, active)), 401)
}

func TestLocalPreviewRevocation(t *testing.T) {
	for name, issue := range map[string]func(string) (string, error){"invite": Invite, "recover": Recover} {
		t.Run(name, func(t *testing.T) {
			cfg := localConfig(t.TempDir())
			s := openLocal(t, cfg)
			h, p := s.Editor(next), s.Preview(next)
			active := localCookie(t, check(t, serveLocal(h, localRequest("GET", localSessionURL)), 204))
			target := localPreview + "/draft/app/"
			start := check(t, serveLocal(p, localRequest("GET", target)), 303)
			r := localRequest("GET", start.Header().Get("Location"), active)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			auth := check(t, serveLocal(h, r), 303)
			end := check(t, serveLocal(p, localRequest("GET", auth.Header().Get("Location"), localCookie(t, start))), 303)
			private := localCookie(t, end)
			check(t, serveLocal(p, localRequest("GET", target, private)), 204)
			code, err := issue(cfg.DataDir)
			if err != nil {
				t.Fatal(err)
			}
			check(t, serveLocal(h, localRequest("GET", localEditor+"/api/model", active)), 401)
			check(t, serveLocal(h, localRequest("GET", localSessionURL)), 401)
			check(t, serveLocal(p, localRequest("POST", target, private)), 401)
			rejectLocal(t, cfg)
			enroll(t, open(t, cfg.DataDir), newKey(t), code)
		})
	}
}
