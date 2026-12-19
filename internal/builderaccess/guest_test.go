package builderaccess

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const operatorOrigin = "https://operator.example"

func TestGuestFreshInstall(t *testing.T) {
	g, err := NewGuestConfig(rand.Text()+rand.Text(), operatorOrigin, editor, preview)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{EditorOrigin: editor, PreviewOrigin: preview, Guest: g}
	reject := func(dir string) {
		t.Helper()
		cfg.DataDir = dir
		if s, err := Open(cfg); err == nil {
			s.Close()
			t.Error("adopted existing workspace")
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	reject(dir)
	if _, err := os.Stat(filepath.Join(dir, "builder-access")); !os.IsNotExist(err) {
		t.Error("created access database on rejected installation")
	}
	dir = t.TempDir()
	open(t, dir).Close()
	reject(dir)
	open(t, dir).Close()
	if _, err := RecoverGuest(dir); err == nil {
		t.Fatal("guest CLI recovered an unmanaged workspace")
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	reject(link)
	reject(filepath.Join(link, "child"))
	cfg.DataDir = filepath.Join(t.TempDir(), "fresh")
	for range 2 {
		s, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	managed := filepath.Join(cfg.DataDir, "builder-access")
	alias := t.TempDir()
	if err := os.Symlink(managed, filepath.Join(alias, "builder-access")); err != nil {
		t.Fatal(err)
	}
	reject(alias)
	alias = t.TempDir()
	if err := os.Mkdir(filepath.Join(alias, "builder-access"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(managed, "access.sqlite"), filepath.Join(alias, "builder-access", "access.sqlite")); err != nil {
		t.Fatal(err)
	}
	reject(alias)
}

func TestGuestManualRecovery(t *testing.T) {
	g, err := NewGuestConfig(rand.Text()+rand.Text(), operatorOrigin, editor, preview)
	if err != nil {
		t.Fatal(err)
	}
	dir, id := t.TempDir(), rand.Text()
	start := func() *Service {
		s, err := Open(Config{DataDir: dir, EditorOrigin: editor, PreviewOrigin: preview, Guest: g})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := start()
	control := func(action string, want int) guestStatus {
		t.Helper()
		out, got := s.transition(controlRequest{Action: action, Assignment: id})
		if got != want {
			t.Fatalf("%s: got %d, want %d", action, got, want)
		}
		return out
	}
	deny := func() {
		t.Helper()
		if _, err := Recover(dir); err == nil {
			t.Fatal("allowed recovery without an active joined guest")
		}
	}
	deny()
	code := control("assign", 200).Invite
	deny()
	h := s.Editor(next)
	const accept = editor + "/api/guest/accept"
	old := cookie(t, check(t, guestPost(h, accept, operatorOrigin, "", "invite="+code), 303), "enrollment")
	key := newKey(t)
	session := enroll(t, s, key, "", old)
	p := previewSession(t, s, session)
	fresh, err := RecoverGuest(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkSignedOut(t, request(h, "GET", sessionURL, "", session))
	check(t, request(s.Preview(next), "POST", preview+"/draft/", "", p), 401)
	check(t, request(h, "POST", login+"begin", `{}`), 401)
	check(t, request(h, "POST", register+"begin", `{}`, old), 401)
	check(t, guestPost(h, accept, operatorOrigin, "", "invite="+code), 401)
	bound := func() {
		t.Helper()
		if out := control("status", 200); out.State != "joined" || out.Assignment != id {
			t.Fatal("lost joined assignment")
		}
		control("assign", 409)
		if _, err := Invite(dir); err == nil {
			t.Fatal("CLI invite replaced recovery")
		}
	}
	bound()
	s.Close()
	s = start()
	bound()
	control("suspend", 200)
	deny()
	control("resume", 200)
	bound()
	h = s.Editor(next)
	check(t, request(h, "POST", register+"begin", `{"invite":"`+fresh+`"}`), 401)
	code, err = Recover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE builder SET expires=0`); err != nil {
		t.Fatal(err)
	}
	bound()
	fresh, err = Recover(dir)
	if err != nil {
		t.Fatal(err)
	}
	check(t, request(h, "POST", register+"begin", `{"invite":"`+code+`"}`), 401)
	enroll(t, s, newKey(t), fresh)
	begin := check(t, request(h, "POST", login+"begin", `{}`), 200)
	check(t, request(h, "POST", login+"finish", response(t, begin, key, false, true, editor), cookie(t, begin, "ceremony")), 401)
	bound()
	control("suspend", 200)
	deny()
}

func guestPost(h http.Handler, target, origin, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	} else {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestGuestLifecycle(t *testing.T) {
	dir := t.TempDir()
	token, id := rand.Text()+rand.Text(), rand.Text()
	g, err := NewGuestConfig(token, operatorOrigin, editor, preview)
	if err != nil {
		t.Fatal(err)
	}
	g.MaxDailyCalls = 4
	cfg := Config{DataDir: dir, EditorOrigin: editor, PreviewOrigin: preview, Guest: g}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	h := s.Editor(next)
	const control = editor + "/api/guest/control"
	const accept = editor + "/api/guest/accept"
	const sessionPath = editor + "/api/access/session"
	const begin = editor + "/api/access/register/begin"
	const finish = editor + "/api/access/register/finish"
	blocked := func() {
		root := check(t, request(h, "GET", editor+"/", ""), 403)
		if root.Header().Get("Cache-Control") != "no-store" || root.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
			root.Body.String() != "This workspace is unavailable. Contact the person who invited you.\n" {
			t.Fatal("expected a generic, uncached editor denial")
		}
		check(t, request(h, "GET", editor+"/api/ready", ""), 204)
		for _, denied := range []*httptest.ResponseRecorder{
			request(h, "GET", sessionPath, ""),
			request(h, "POST", editor+"/", ""),
			request(s.Preview(next), "GET", preview+"/", ""),
			request(s.Live(next), "GET", "https://live.example/", ""),
			request(s.Live(next), "GET", editor+"/", ""),
		} {
			if check(t, denied, 403).Body.Len() != 0 {
				t.Fatal("unexpected response body outside editor GET /")
			}
		}
		if s.DailyCalls() != 0 {
			t.Fatal("spend enabled")
		}
	}
	blocked()
	for _, x := range [][4]string{
		{preview + "/api/guest/control", "", token, `{"action":"status"}`},
		{control, editor, token, `{"action":"status"}`},
		{control, "", rand.Text(), `{"action":"status"}`},
		{control + "?x", "", token, `{"action":"status"}`},
		{control, "", token, `{"action":"status","extra":0}`},
		{control, "", token, `{"action":"status"} {}`},
		{control, "", token, `{"action":"status","action":"status"}`},
		{control, "", token, `{"action":"assign","assignment":"guess","dailyCalls":0}`},
		{control, "", token, `{"action":"status"}` + strings.Repeat(" ", 1024)},
	} {
		w := guestPost(h, x[0], x[1], x[2], x[3])
		if w.Code < 400 || strings.Contains(w.Body.String(), token) || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("unsafe control")
		}
	}
	action := func(a, key string, n, want int) map[string]any {
		t.Helper()
		w := check(t, guestPost(h, control, "", token, fmt.Sprintf(`{"action":%q,"assignment":%q,"dailyCalls":%d}`, a, key, n)), want)
		if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), token) {
			t.Fatal("secret exposure")
		}
		var b map[string]any
		if want == 200 {
			if json.Unmarshal(w.Body.Bytes(), &b) != nil || b["maxDailyCalls"] != float64(4) || a != "assign" && b["invite"] != nil {
				t.Fatal("invalid response")
			}
		}
		return b
	}
	if action("status", "", 0, 200)["state"] != "available" {
		t.Fatal("not available")
	}
	action("assign", id, 5, 400)
	action("assign", token, 0, 400)
	first := action("assign", id, 2, 200)["invite"].(string)
	action("assign", rand.Text(), 1, 409)
	action("limit", rand.Text(), 0, 409)
	code := action("assign", id, 2, 200)["invite"].(string)
	if code == first || s.DailyCalls() != 2 {
		t.Fatal("retry")
	}
	for _, x := range [][3]string{{preview + "/api/guest/accept", operatorOrigin, code}, {accept, editor, code}, {accept, operatorOrigin, first}, {accept, operatorOrigin, code + "&invite=" + code}} {
		if w := guestPost(h, x[0], x[1], "", "invite="+x[2]); w.Code < 400 || len(w.Result().Cookies()) != 0 {
			t.Fatal("unsafe accept")
		}
	}
	w := check(t, guestPost(h, accept, operatorOrigin, "", "invite="+code), 303)
	if w.Header().Get("Location") != "/" {
		t.Fatal("redirect")
	}
	enroll := cookie(t, w, "enrollment")
	check(t, guestPost(h, editor+"/mcp", "", token, `{}`), 401)
	check(t, guestPost(h, editor+"/api/projects", "", token, `{}`), 401)
	check(t, request(h, "POST", control, `{"action":"status"}`, enroll), 403)
	if check(t, request(h, "GET", sessionPath, "", enroll), 200).Header().Get("X-Schematic-Enrollment") != "pending" {
		t.Fatal("missing enrollment")
	}
	check(t, request(h, "GET", editor+"/api/projects", "", enroll), 401)
	check(t, request(h, "POST", begin, `{"invite":"wrong"}`, enroll), 401)
	key := newKey(t)
	w = check(t, request(h, "POST", begin, `{}`, enroll), 200)
	w = check(t, request(h, "POST", finish, response(t, w, key, true, true, editor), cookie(t, w, "ceremony"), enroll), 204)
	session := cookie(t, w, "builder")
	cleared := false
	for _, c := range w.Result().Cookies() {
		if strings.HasSuffix(c.Name, "-enrollment") && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("cookie not cleared")
	}
	check(t, request(h, "GET", sessionPath, "", session), 204)
	check(t, request(h, "POST", control, `{"action":"status"}`, session), 403)
	check(t, guestPost(h, accept, operatorOrigin, "", "invite="+code), 401)
	if action("status", "", 0, 200)["state"] != "joined" {
		t.Fatal("not joined")
	}
	action("assign", id, 1, 409)
	w = check(t, request(h, "POST", editor+"/api/access/login/begin", `{}`), 200)
	stale := response(t, w, key, false, true, editor)
	action("limit", id, 3, 200)
	stream := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		request(s.Editor(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(stream)
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
		})), "GET", editor+"/api/projects", "", session)
	}()
	select {
	case <-stream:
	case <-time.After(time.Second):
		t.Fatal("stream blocked")
	}
	if action("suspend", id, 0, 200)["state"] != "suspended" {
		t.Fatal("not suspended")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream not revoked")
	}
	blocked()
	action("resume", id, 0, 200)
	check(t, request(h, "GET", sessionPath, "", session), 200)
	check(t, request(h, "POST", editor+"/api/access/login/finish", stale, cookie(t, w, "ceremony")), 401)
	if s.DailyCalls() != 3 {
		t.Fatal("lost budget")
	}
	w = check(t, request(h, "POST", editor+"/api/access/login/begin", `{}`), 200)
	check(t, request(h, "POST", editor+"/api/access/login/finish", response(t, w, key, false, true, editor), cookie(t, w, "ceremony")), 204)
	action("retire", id, 0, 200)
	s.Close()
	s, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h = s.Editor(next)
	blocked()
	action("resume", id, 0, 409)
	action("assign", id, 1, 409)
	if action("status", "", 0, 200)["state"] != "retired" {
		t.Fatal("retirement lost")
	}
	cfg.Guest = nil
	if other, err := Open(cfg); err == nil {
		other.Close()
		t.Fatal("role downgrade")
	}
	if _, err := Recover(dir); err == nil {
		t.Fatal("CLI takeover")
	}
}

func TestGuestConcurrentAssign(t *testing.T) {
	token := rand.Text() + rand.Text()
	g, err := NewGuestConfig(token, operatorOrigin, editor, preview)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: t.TempDir(), EditorOrigin: editor, PreviewOrigin: preview, Guest: g}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.Editor(next)
	done := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			done <- guestPost(h, editor+"/api/guest/control", "", token, `{"action":"assign","assignment":"`+rand.Text()+`","dailyCalls":0}`)
		}()
	}
	a, b := <-done, <-done
	if a.Code != 200 {
		a, b = b, a
	}
	check(t, a, 200)
	check(t, b, 409)
	check(t, guestPost(s.Live(next), "https://live.example/api/guest/control", "", token, `{"action":"status"}`), 403)
	var out struct{ Invite string }
	if json.Unmarshal(a.Body.Bytes(), &out) != nil {
		t.Fatal("bad response")
	}
	s.now = func() time.Time { return time.Now().Add(16 * time.Minute) }
	check(t, guestPost(h, editor+"/api/guest/accept", operatorOrigin, "", "invite="+out.Invite), 401)
	cfg.DataDir = t.TempDir()
	if _, err := Invite(cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(cfg); err == nil {
		other.Close()
		t.Fatal("adopted unmanaged workspace")
	}
}
