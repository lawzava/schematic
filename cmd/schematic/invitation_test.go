package main

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lawzava/schematic/internal/builderaccess"
)

func TestInvitationOperator(t *testing.T) {
	v := hostedEnv(t.TempDir())
	path := filepath.Join(t.TempDir(), "pool")
	v["SCHEMATIC_INVITE_POOL"] = path
	key := rand.Text() + rand.Text()
	slot := fmt.Sprintf(`{"origin":"https://oak.test:9443","token":%q}`, key)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reject := func() {
		t.Helper()
		if _, err := parseConfig(nil, env(v)); err == nil || strings.Contains(err.Error(), key) {
			t.Fatal("invalid configuration accepted or disclosed")
		}
	}
	reject()
	for _, body := range []string{"[]", `[{"extra":true,` + slot[1:] + `]`, "[" + slot + "," + strings.Replace(slot, "oak", "elm", 1) + "]", "[" + slot + "," + strings.Replace(slot, key, rand.Text()+rand.Text(), 1) + "]"} {
		write(body)
		reject()
	}
	for _, origin := range []string{"https://editor.test", "https://preview.test:9000", "https://live.test", "http://oak.test", "https://oak.test/", "https://user@oak.test", "https://oak.test?x", "https://oak.test:443"} {
		write("[" + strings.Replace(slot, "https://oak.test:9443", origin, 1) + "]")
		reject()
	}
	write("[" + slot + "]")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	v["SCHEMATIC_HOSTED"] = "no"
	reject()
	v["SCHEMATIC_HOSTED"] = "yes"
	v["SCHEMATIC_MCP_TOKEN"] = key
	reject()
	v["SCHEMATIC_MCP_TOKEN"] = rand.Text()
	c, err := parseConfig(nil, env(v))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(llmConfig(c, func() []string { return nil }).Secrets(), key) {
		t.Fatal("missing pool token guard")
	}
	access, err := builderaccess.Open(builderaccess.Config{DataDir: c.DataDir, EditorOrigin: c.EditorURL, PreviewOrigin: c.AppsURL, MCPDigest: c.mcpDigest})
	if err != nil {
		t.Fatal(err)
	}
	defer access.Close()
	handler := func() http.Handler { return (bindings{}).servers(c, access, http.NotFoundHandler())[0].Handler }
	request := func(method, path, origin, host string, want int) *http.Response {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+v["SCHEMATIC_MCP_TOKEN"])
		w := httptest.NewRecorder()
		handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d", path, w.Code, want)
		}
		return w.Result()
	}
	const join = "/api/invitations/join"
	request("POST", join, c.EditorURL, "editor.test", 404)
	c.invitations, err = c.pool.Open(c.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.invitations.Close()
	request("GET", "/api/invitations", "", "editor.test", 401)
	request("POST", "/api/invitations/create", c.EditorURL, "editor.test", 401)
	request("POST", join, c.EditorURL, "other.test", 403)
	request("POST", join, "https://other.test", "editor.test", 403)
	request("POST", join, "", "editor.test", 403)
	request("POST", join, c.EditorURL, "editor.test", 403)
	if request("GET", "/", "", "editor.test", 404).Header.Get("Referrer-Policy") != "strict-origin" {
		t.Fatal("form handoff loses origin")
	}
	resp := request("GET", "/api/access/session", "", "editor.test", 200)
	if resp.Header.Get("X-Schematic-Invitations") != "enabled" || len(resp.Cookies()) != 1 {
		t.Fatal("missing activation")
	}
	cookie := resp.Cookies()[0]
	if !strings.HasPrefix(cookie.Name, "__Host-") || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" || cookie.Domain != "" || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatal("unsafe cookie")
	}
	r := httptest.NewRequest("POST", join, strings.NewReader(`{"name":"Guest","token":"`+rand.Text()+`"}`))
	r.Host = "editor.test"
	r.Header.Set("Origin", c.EditorURL)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	handler().ServeHTTP(w, r)
	if w.Code != 410 || !strings.Contains(w.Body.String(), `"inactive"`) {
		t.Fatal("join not public or did not validate token", w.Code)
	}
}
