package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestPilotGatewayBoundary(t *testing.T) {
	vars, password := pilotEnv(t)
	cfg, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Pilot
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, k := range []string{"Authorization", "Proxy-Authorization", "Forwarded", "X-Forwarded-Host", "X-Forwarded-For", "X-Real-IP"} {
			if r.Header.Get(k) != "" {
				t.Errorf("forwarded %s", k)
			}
		}
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "//outside.test/", 302)
		case "/absolute", "/backslash", "/spaces":
			w.Header().Set("Location", map[string]string{
				"/absolute": "https://outside.test/", "/backslash": `\\outside.test`, "/spaces": " //outside.test/",
			}[r.URL.Path])
			w.WriteHeader(303)
		default:
			if r.Host != p.hosts[pilotPreview] && r.Host != p.hosts[pilotLive] {
				t.Error("lost original app authority")
			}
			w.WriteHeader(204)
		}
	}))
	defer backend.Close()
	for _, tc := range []struct {
		role       int
		path, user string
		want       int
	}{
		{pilotPreview, "/", "builder", 204},
		{pilotPreview, "/redirect", "builder", 502},
		{pilotPreview, "/absolute", "builder", 502},
		{pilotPreview, "/backslash", "builder", 502},
		{pilotPreview, "/spaces", "builder", 502},
		{pilotLive, "/", "builder", 204},
		{pilotLive, "/", "bearer", 204},
	} {
		h := appProxy("http://"+p.hosts[tc.role], backend.Listener.Addr().String(), "test", true)
		r := httptest.NewRequest("POST", tc.path, nil)
		r.Host = p.hosts[tc.role]
		switch tc.user {
		case "bearer":
			r.Header.Set("Authorization", "Bearer "+password)
		default:
			r.SetBasicAuth(tc.user, password)
		}
		for _, k := range []string{"Proxy-Authorization", "Forwarded", "X-Forwarded-Host", "X-Forwarded-For", "X-Real-IP"} {
			r.Header.Set(k, "untrusted")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%+v: got %d", tc, w.Code)
		}
	}
}

func TestPilotCookieSeparation(t *testing.T) {
	vars, _ := pilotEnv(t)
	cfg, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			http.SetCookie(w, &http.Cookie{Name: "schematic_session_web", Value: r.URL.Query().Get("value"),
				Path: "/prod/web/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
		}
		fmt.Fprint(w, r.Header.Get("Cookie"))
	}))
	defer backend.Close()
	jar := newBrowser(t).c.Jar
	for _, step := range []struct{ port, set, want string }{
		{"7102", "first", ""}, {"7202", "second", ""},
		{"7102", "", "schematic_session_web=first"}, {"7202", "", "schematic_session_web=second"},
	} {
		host := "127.0.0.1:" + step.port
		cfg.Pilot.hosts[pilotLive] = host
		u := &url.URL{Scheme: "http", Host: host, Path: "/prod/web/auth/me"}
		method := "GET"
		if step.set != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, u.Path+"?value="+step.set, nil)
		r.Host = host
		r.AddCookie(&http.Cookie{Name: "unrelated", Value: "other"})
		for _, c := range jar.Cookies(u) {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		appProxy("http://"+host, backend.Listener.Addr().String(), "test", true).ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != step.want {
			t.Errorf("port %s: %d cookies %q, want %q", step.port, w.Code, w.Body, step.want)
		}
		cookies := w.Result().Cookies()
		if step.set != "" && (len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Path != "/prod/web/" || cookies[0].SameSite != http.SameSiteLaxMode) {
			t.Fatal("lost session cookie attributes")
		}
		jar.SetCookies(u, cookies)
	}
}

func TestPilotStreamsAndCancels(t *testing.T) {
	vars, password := pilotEnv(t)
	cfg, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(stopped)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, "data: ready")
		w.(http.Flusher).Flush()
		select {
		case <-ctx.Done():
		case <-r.Context().Done():
		}
	}))
	defer backend.Close()
	gateway := httptest.NewServer(appProxy(cfg.AppsURL, backend.Listener.Addr().String(), "test", true))
	defer gateway.Close()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, gateway.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = cfg.Pilot.hosts[pilotPreview]
	r.SetBasicAuth("builder", password)
	resp, err := gateway.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	resp.Body.Close()
	if err != nil || line != "data: ready\n" {
		t.Fatalf("first event: %q, %v", line, err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("upstream did not cancel")
	case <-stopped:
	}
}
