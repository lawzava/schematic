package invitations

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/internal/builderaccess"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixture struct {
	*Service
	pool          Pool
	dir           string
	hosts         map[string]http.Handler
	offline, lost atomic.Bool
}

func setup(t *testing.T) *fixture {
	f := &fixture{dir: t.TempDir(), hosts: map[string]http.Handler{}}
	for _, host := range []string{"oak.test", "elm.test"} {
		slot := Slot{Origin: "https://" + host, Token: rand.Text() + rand.Text()}
		cfg, err := builderaccess.NewGuestConfig(slot.Token, "https://operator.test", slot.Origin)
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxDailyCalls = 10
		guest, err := builderaccess.Open(builderaccess.Config{DataDir: t.TempDir(), EditorOrigin: slot.Origin, PreviewOrigin: "https://preview." + host, Guest: cfg})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { guest.Close() })
		f.hosts[host] = guest.Editor(http.NotFoundHandler())
		f.pool = append(f.pool, slot)
	}
	f.open(t)
	t.Cleanup(func() { f.Close() })
	return f
}

func (f *fixture) open(t *testing.T) {
	var err error
	f.Service, err = f.pool.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if f.offline.Load() {
			return nil, io.ErrUnexpectedEOF
		}
		w := httptest.NewRecorder()
		f.hosts[r.URL.Host].ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), `"invite"`) && f.lost.Swap(false) {
			return nil, io.ErrUnexpectedEOF
		}
		return w.Result(), nil
	})
}

func (f *fixture) call(path, body string, c *http.Cookie) *httptest.ResponseRecorder {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := httptest.NewRequest(method, "/api/invitations"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func (f *fixture) check(t *testing.T, path, body string, c *http.Cookie, want int) string {
	t.Helper()
	w := f.call(path, body, c)
	s := w.Body.String()
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(s, "assignment") || strings.Contains(s, f.pool[0].Token) || want >= 400 && !strings.Contains(s, `"code"`) {
		t.Fatalf("%s got %d want %d, check response privacy and code", path, w.Code, want)
	}
	return s
}

func browser(s *Service) *http.Cookie {
	w := httptest.NewRecorder()
	s.Session(w, httptest.NewRequest("GET", "/api/access/session", nil))
	return w.Result().Cookies()[0]
}

func (f *fixture) create(t *testing.T, n int) string {
	t.Helper()
	var out struct{ Token string }
	err := json.Unmarshal([]byte(f.check(t, "/create", fmt.Sprintf(`{"label":"Team","maxUses":%d}`, n), nil, 200)), &out)
	if err != nil || len(out.Token) < 26 {
		t.Fatal("missing token")
	}
	return fmt.Sprintf(`{"token":%q,"name":"Visitor"}`, out.Token)
}

func TestConcurrentClaims(t *testing.T) {
	for _, n := range []int{0, 1} {
		f := setup(t)
		body := f.create(t, n)
		results := make(chan *httptest.ResponseRecorder, 8)
		for range cap(results) {
			go func() { results <- f.call("/join", body, browser(f.Service)) }()
		}
		origins := map[string]bool{}
		for range cap(results) {
			w := <-results
			if w.Code == 409 {
				continue
			}
			var out struct{ Origin, Invite string }
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Invite == "" || origins[out.Origin] {
				t.Fatalf("bad or duplicate handoff %d", w.Code)
			}
			origins[out.Origin] = true
		}
		if len(origins) != len(f.pool)-n {
			t.Errorf("got %d origins, ceiling %d", len(origins), n)
		}
	}
}

func TestJoinedRetryAndMismatchedGuest(t *testing.T) {
	f := setup(t)
	delete(f.keys, f.pool[1].Origin)
	body := f.create(t, 0)
	cookie := browser(f.Service)
	var first handoff
	if err := json.Unmarshal([]byte(f.check(t, "/join", body, cookie, 200)), &first); err != nil {
		t.Fatal(err)
	}
	var assignment string
	if err := f.db.QueryRow("SELECT assignment FROM members").Scan(&assignment); err != nil {
		t.Fatal(err)
	}
	f.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		var cmd command
		if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.Action != "status" || r.URL.Scheme+"://"+r.URL.Host != first.Origin {
			t.Error("unexpected mutation or target")
		}
		w := httptest.NewRecorder()
		json.NewEncoder(w).Encode(status{State: "joined", Assignment: assignment})
		return w.Result(), nil
	})
	if got := f.check(t, "/join", body, cookie, 200); got != fmt.Sprintf(`{"origin":%q}`, first.Origin) {
		t.Fatal("joined response must only contain the original editor")
	}
	assignment = rand.Text()
	f.check(t, "/join", body, cookie, 503)
}

func TestControlBoundaries(t *testing.T) {
	f := setup(t)
	first := f.pool[0].Origin
	key := f.keys[first]
	f.keys[first] = rand.Text() + rand.Text()
	if _, code := f.control(context.Background(), first, command{Action: "status"}); code != unavailable {
		t.Fatal("accepted incorrect control credential")
	}
	f.keys[first] = key
	if _, code := f.control(context.Background(), first, command{Action: "assign", Assignment: rand.Text()}); code != "" {
		t.Fatal(code)
	}
	body := f.create(t, 0)
	if strings.Contains(f.check(t, "/join", body, browser(f.Service), 200), first) {
		t.Fatal("adopted existing assignment")
	}
	f.check(t, "/join", body, browser(f.Service), 409)
}

func TestControlRedirect(t *testing.T) {
	f := setup(t)
	if controlClient().Transport.(*http.Transport).Proxy != nil {
		t.Fatal("environment proxy enabled")
	}
	var calls atomic.Int32
	f.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		w := httptest.NewRecorder()
		w.Header().Set("Location", "https://other.test/")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return w.Result(), nil
	})
	if _, code := f.control(context.Background(), f.pool[0].Origin, command{Action: "status"}); code != unavailable || calls.Load() != 1 {
		t.Fatal("followed guest redirect")
	}
}

func TestRetryAndRoster(t *testing.T) {
	f := setup(t)
	body := f.create(t, 1)
	c := browser(f.Service)
	f.offline.Store(true)
	f.check(t, "/join", body, c, 503)
	f.offline.Store(false)
	f.lost.Store(true)
	f.check(t, "/join", body, c, 503)
	f.Close()
	f.open(t)
	f.check(t, "/join", body, browser(f.Service), 409)
	first := f.check(t, "/join", body, c, 200)
	if !strings.Contains(first, `"invite"`) || strings.Contains(first, "Visitor") || strings.Contains(first, "Team") {
		t.Fatal("bad handoff")
	}
	var d Dashboard
	if err := json.Unmarshal([]byte(f.check(t, "", "", nil, 200)), &d); err != nil || len(d.Members) != 1 || d.Members[0].State != "pending" || d.Members[0].DailyCalls != 0 || d.Links[0].Uses != 1 || d.Capacity.Available != 1 {
		t.Fatal("incorrect dashboard", err)
	}
	change := func(action string, daily, want int) {
		t.Helper()
		f.check(t, "/member", fmt.Sprintf(`{"id":%q,"action":%q,"dailyCalls":%d}`, d.Members[0].ID, action, daily), nil, want)
	}
	change("assign", 0, 400)
	change("limit", 11, 409)
	change("limit", 3, 200)
	change("suspend", 0, 200)
	f.check(t, "/join", body, c, 409)
	change("resume", 0, 200)
	if !strings.Contains(f.check(t, "", "", nil, 200), `"dailyCalls":3`) {
		t.Fatal("limit not applied")
	}
	f.check(t, "/revoke", fmt.Sprintf(`{"id":%q}`, d.Links[0].ID), nil, 200)
	f.check(t, "/join", body, c, 410)
	change("retire", 0, 200)
	change("resume", 0, 409)
	f.check(t, "/join", f.create(t, 0), browser(f.Service), 200)
	f.check(t, "/join", f.create(t, 0), browser(f.Service), 409)
}

func TestExpiryAndValidation(t *testing.T) {
	f := setup(t)
	for _, payload := range []string{`{"label":" "}`, `{"label":"Team","ttlDays":0}`, `{"label":"Team","ttlDays":31}`, `{"label":"Team","maxUses":-1}`, `{"label":"Team","other":1}`, `{"label":"Team"}{}`, strings.Repeat("x", 9000)} {
		f.check(t, "/create", payload, nil, 400)
	}
	body := f.create(t, 0)
	f.check(t, "/join", body, nil, 403)
	for range 120 {
		f.check(t, "/join", `{}`, browser(f.Service), 400)
	}
	f.check(t, "/join", `{}`, browser(f.Service), 429)
	f.check(t, "/join", body, browser(f.Service), 200)
	f.now = func() time.Time { return time.Now().Add(7*24*time.Hour + time.Second) }
	f.check(t, "/join", body, browser(f.Service), 410)
}

type upload struct {
	io.Reader
	onRead func()
}

func (u upload) Read(p []byte) (int, error) {
	u.onRead()
	return u.Reader.Read(p)
}

func TestJoinUploadDoesNotReserveSlot(t *testing.T) {
	f := setup(t)
	body := upload{strings.NewReader(f.create(t, 1)), func() {
		if len(f.joins) != 0 {
			t.Fatal("reading body occupied a join slot")
		}
	}}
	r := httptest.NewRequest("POST", "/api/invitations/join", body)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(browser(f.Service))
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("join returned %d", w.Code)
	}
}

func TestJoinBudgets(t *testing.T) {
	f := setup(t)
	now := time.Now()
	f.now = func() time.Time { return now }
	first, second := f.create(t, 1), f.create(t, 1)
	forged := func() string {
		return fmt.Sprintf(`{"token":%q,"name":"Visitor"}`, rand.Text())
	}
	for range 120 {
		f.check(t, "/join", forged(), browser(f.Service), 410)
	}
	f.check(t, "/join", forged(), browser(f.Service), 429)
	c := browser(f.Service)
	f.check(t, "/join", first, c, 200)
	for range 119 {
		f.check(t, "/join", first, browser(f.Service), 409)
	}
	f.check(t, "/join", first, c, 429)
	f.check(t, "/join", second, browser(f.Service), 200)
	now = now.Add(time.Minute)
	f.check(t, "/join", first, c, 200)
}
