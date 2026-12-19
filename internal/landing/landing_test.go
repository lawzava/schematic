package landing

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func request(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func openSite(t *testing.T, dir string) *Site {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPublicSurface(t *testing.T) {
	s := openSite(t, t.TempDir())
	for _, path := range []string{"/api/rows", "/api/waitlist", "/editor", "/mcp", "/draft/", "/prod/", "/waitlist.sqlite", "/waitlist"} {
		if w := request(s, "GET", path, ""); w.Code != 404 && w.Code != 405 {
			t.Errorf("%s served: %d", path, w.Code)
		}
	}
	w := request(s, "GET", "/api/health", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("health: %d %s", w.Code, w.Body)
	}
	w = request(s, "GET", "/", "")
	for _, want := range []string{`method="post"`, `action="/waitlist"`, `name="email"`, `<details`, `<svg`, `id="invite"`, "invite code", "Create passkey"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "<script") {
			t.Fatalf("expected script-free page with %s, status %d", want, w.Code)
		}
	}
	if icon := request(s, "GET", "/favicon.svg", ""); icon.Code != 200 || !strings.HasPrefix(icon.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatal("missing icon")
	}
}

func TestWaitlistFormOriginOverHTTP(t *testing.T) {
	s := openSite(t, t.TempDir())
	// On plain HTTP, browsers can omit Sec-Fetch-Site and rely on Origin.
	// With no-referrer, even a local form submission sends Origin: null.
	if got := request(s, "GET", "/", "").Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Errorf("form referrer policy = %q, want same-origin", got)
	}
	const site = "http://pilot.test:8080"
	for origin, want := range map[string]int{site: 303, "null": 403, "http://other.test": 403} {
		r := httptest.NewRequest("POST", site+"/waitlist", strings.NewReader("email=test%40example.invalid"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Origin %q: got %d, want %d", origin, w.Code, want)
		}
	}
}

func TestWaitlistConcurrentRestart(t *testing.T) {
	dir := t.TempDir()
	s := openSite(t, dir)
	email := "a&b+garden" + "@" + "example.invalid"
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			value := email
			if i%2 == 0 {
				value = " " + strings.ToUpper(email) + " "
			}
			w := request(s, "POST", "/waitlist", "email="+url.QueryEscape(value))
			if w.Code != 303 || w.Header().Get("Location") != "/joined#signup" || strings.Contains(w.Body.String(), email) {
				t.Errorf("signup: %d %v", w.Code, w.Header())
			}
		})
	}
	wg.Wait()
	s.Close()
	s = openSite(t, dir)
	w := request(s, "GET", "/joined", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `role="status"`) || strings.Contains(w.Body.String(), "example.invalid") {
		t.Fatal("wrong confirmation")
	}
	var out bytes.Buffer
	if err := Export(t.Context(), dir, &out); err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Email  string `json:"email"`
		Joined string `json:"joined_at"`
	}
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Email != email || rows[0].Joined == "" {
		t.Fatalf("export %s: %v", out.String(), err)
	}
}

func TestInvalidSignupAndRetry(t *testing.T) {
	dir := t.TempDir()
	s := openSite(t, dir)
	form := "email=first%40example.invalid"
	for _, body := range []string{
		"", "email=bad", "email=a%40b", "email=x..y%40example.invalid", "email=x%40-a.invalid",
		"email=x%40example.123", form + "&other=a", form + "&" + form, form + "%0Aextra",
		form + "&bad=%", "email=" + strings.Repeat("x", 65) + "%40example.invalid",
	} {
		w := request(s, "POST", "/waitlist", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `role="alert"`) || strings.Contains(w.Body.String(), "example.invalid") {
			t.Errorf("invalid %q: %d", body, w.Code)
		}
	}
	if w := request(s, "POST", "/waitlist", strings.Repeat("x", 4096)); w.Code != 413 {
		t.Fatalf("oversize: %d", w.Code)
	}
	var out bytes.Buffer
	if err := Export(t.Context(), dir, &out); err != nil || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("invalid input saved: %s %v", out.String(), err)
	}
	s.Close()
	w := request(s, "POST", "/waitlist", form)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `role="alert"`) || strings.Contains(w.Body.String(), "example.invalid") {
		t.Fatalf("storage failure: %d", w.Code)
	}
}

func TestSignupRateBound(t *testing.T) {
	s := openSite(t, t.TempDir())
	for range 100 {
		w := request(s, "POST", "/waitlist", "")
		if w.Code == 429 && w.Header().Get("Retry-After") != "" {
			return
		}
	}
	t.Fatal("no rate limit")
}
