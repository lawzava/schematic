package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/internal/builderaccess"
)

func TestInstallationAccess(t *testing.T) {
	editor, preview := freePort(t), freePort(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	args := []string{"-addr", editor, "-apps-addr", preview, "-data", t.TempDir()}
	go func() { done <- run(ctx, args, env(nil)) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := client.Get("http://" + editor + "/api/ready")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("not ready", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, tc := range []struct {
		addr, host, path string
		code             int
	}{
		{editor, "localhost", "/api/links", 401},
		{editor, "localhost", "/api/access/session", 200},
		{editor, "localhost", "/mcp", 401},
		{editor, "other.test", "/api/links", 403},
		{preview, "preview.localhost", "/draft/", 303},
		{preview, "live.localhost", "/draft/", 404},
		{preview, "other.test", "/draft/", 403},
	} {
		r, _ := http.NewRequest("GET", "http://"+tc.addr+tc.path, nil)
		r.Host = tc.host + listenerPort(tc.addr)
		r.SetBasicAuth("builder", "unused")
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.code || resp.Header.Get("WWW-Authenticate") != "" {
			t.Errorf("%s%s got %d want %d", tc.host, tc.path, resp.StatusCode, tc.code)
		}
		if tc.code == 303 && !strings.HasPrefix(resp.Header.Get("Location"), "http://localhost"+listenerPort(editor)+"/api/access/preview?request=") {
			t.Error("wrong editor redirect")
		}
	}
}

func TestRecoveryRequiresVerification(t *testing.T) {
	err := run(t.Context(), []string{"recover", "-data", t.TempDir()}, env(nil))
	if err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("missing operator verification: %v", err)
	}
}

func TestOperatorEnrollment(t *testing.T) {
	dir := t.TempDir()
	const origin = "https://editor.example.test"
	service, err := builderaccess.Open(builderaccess.Config{DataDir: dir, EditorOrigin: origin, PreviewOrigin: "https://preview.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	begin := func(code string, want int) {
		r := httptest.NewRequest("POST", "/api/access/register/begin", strings.NewReader(fmt.Sprintf(`{"invite":%q}`, code)))
		r.Host = "editor.example.test"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		service.Editor(http.NotFoundHandler()).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("register: %d want %d", w.Code, want)
		}
	}
	var out bytes.Buffer
	if err := enrollment("invite", []string{"-data", dir}, env(nil), &out); err != nil {
		t.Fatal(err)
	}
	first := strings.TrimSpace(out.String())
	begin(first, 200)
	out.Reset()
	if err := enrollment("recover", []string{"-data", dir, "-confirm-identity"}, env(nil), &out); err != nil {
		t.Fatal(err)
	}
	begin(first, 401)
	begin(strings.TrimSpace(out.String()), 200)
}

func TestInstallationLinks(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		vars := map[string]string{}
		if hosted {
			vars = hostedEnv(t.TempDir())
			delete(vars, "SCHEMATIC_APPS_URL")
			delete(vars, "SCHEMATIC_PROD_URL")
			vars["SCHEMATIC_PREVIEW_ORIGIN"] = "https://preview.test"
			vars["SCHEMATIC_LIVE_ORIGIN"] = "https://live.test"
		}
		cfg, err := parseConfig(nil, env(vars))
		if err != nil {
			t.Fatal(err)
		}
		b, err := cfg.installation()
		if err != nil {
			t.Fatal(err)
		}
		if b.preview == cfg.AppsAddr || b.live == cfg.ProdAddr {
			t.Fatal("Caddy exposed")
		}
		preview, live := cfg.appOrigins()
		if hosted {
			if preview != "https://preview.test" || live != "https://live.test" {
				t.Fatal(preview, live)
			}
		} else if preview != "http://preview.localhost:8081" || live != "http://live.localhost:8081" || cfg.EditorURL != "http://localhost:8080" {
			t.Fatal(preview, live, cfg.EditorURL)
		}
	}
}
