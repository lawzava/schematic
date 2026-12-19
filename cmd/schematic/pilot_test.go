package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/internal/builderaccess"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/ui/starter"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var fixtureToken = fmt.Sprintf("%x", sha256.Sum256([]byte(rand.Text())))

func pilotEnv(t *testing.T) (map[string]string, string) {
	password := fixtureToken
	return map[string]string{
		"SCHEMATIC_DATA": t.TempDir(), "SCHEMATIC_PROJECT_NAME": "Studio",
		"SCHEMATIC_PILOT_HOST":  "127.0.0.1",
		"SCHEMATIC_PILOT_PORTS": "7100,7101,7102",
		"SCHEMATIC_MCP_TOKEN":   password,
	}, password
}

func TestPilotConfig(t *testing.T) {
	vars, _ := pilotEnv(t)
	delete(vars, "SCHEMATIC_PROJECT_NAME")
	if _, err := parsePilot(nil, env(vars)); err == nil || !strings.Contains(err.Error(), "project-name") {
		t.Fatalf("missing private project name: %v", err)
	}
	vars["SCHEMATIC_PROJECT_NAME"] = "Studio"
	vars["SCHEMATIC_ADDR"] = ":8080"
	cfg, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "127.0.0.1:8080" || cfg.AppsAddr != "127.0.0.1:8081" || cfg.ProdAddr != "127.0.0.1:8082" ||
		cfg.FakeLLM || cfg.Hosted || cfg.Pilot == nil || cfg.AppsURL != "http://preview.localhost:7101" || cfg.ProdURL != "http://live.localhost:7102" {
		t.Fatal("incorrect pilot listener defaults")
	}
	for key, bad := range map[string][]string{
		"SCHEMATIC_ADDR":                  {"0.0.0.0:9090"},
		"SCHEMATIC_PROJECT_NAME":          {"", " ", "bad\nname"},
		"SCHEMATIC_DATA":                  {"", ".", "/", "/data/.."},
		"SCHEMATIC_FAKE_LLM":              {"1"},
		"SCHEMATIC_PILOT_PASSWORD":        {"not-allowed"},
		"SCHEMATIC_HOSTED":                {"true"},
		"SCHEMATIC_PILOT_PASSWORD_SHA256": {"bad", strings.Repeat("x", 64), strings.Repeat("a", 64)},
		"SCHEMATIC_PILOT_HOST":            {"", "0.0.0.0", "outside.test", "127.0.0.1:80"},
		"SCHEMATIC_PILOT_PORTS":           {"", "1,2", "1,2,2", "01,2,3", "80,2,3", "1,2,65536"},
	} {
		old := vars[key]
		for _, v := range bad {
			vars[key] = v
			if _, err := parsePilot(nil, env(vars)); err == nil {
				t.Errorf("accepted invalid %s", key)
			}
		}
		vars[key] = old
	}
	if _, err := parsePilot([]string{"-fake-llm"}, env(vars)); err == nil {
		t.Fatal("accepted flags")
	}
	host := net.IPv4(100, 64, 0, 1).String()
	vars["SCHEMATIC_PILOT_HOST"] = host
	if _, err := parsePilot(nil, env(vars)); err == nil {
		t.Fatal("accepted plain HTTP on IP")
	}
	vars["SCHEMATIC_EDITOR_ORIGIN"] = "https://editor.example.test"
	vars["SCHEMATIC_PREVIEW_ORIGIN"] = "https://preview.example.test"
	vars["SCHEMATIC_LIVE_ORIGIN"] = "https://live.example.test"
	cfg, err = parsePilot(nil, env(vars))
	if err != nil || cfg.AppsURL != vars["SCHEMATIC_PREVIEW_ORIGIN"] || cfg.ProdURL != vars["SCHEMATIC_LIVE_ORIGIN"] {
		t.Fatal("configured origins", err)
	}
}

func TestPilotSubmissions(t *testing.T) {
	for _, tc := range []struct {
		name, path, form, location, text string
		build                            func(string, string, int64, string, func() string) ([]byte, error)
	}{
		{"poll", "poll/yes", "", "vote", "<dt>Yes</dt><dd>1</dd>", starter.Poll},
		{"waitlist", "waitlist/join", "email=test%40example.invalid", "join?joined=1", "Thanks", starter.Waitlist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vars, _ := pilotEnv(t)
			cfg, err := parsePilot(nil, env(vars))
			if err != nil {
				t.Fatal(err)
			}
			e := newDraftEnvWith(t, func(c *config) {
				cfg.AppsAddr, cfg.ProdAddr, cfg.DataDir, cfg.GoCache = c.AppsAddr, freePort(t), c.DataDir, c.GoCache
				cfg.ingressKey = "test"
				*c = cfg
			})
			n := 0
			change, err := tc.build("tab", "start", e.head(), "Ready?", func() string {
				n++
				return fmt.Sprintf("%026d", n)
			})
			if err != nil {
				t.Fatal(err)
			}
			request := func(role int, target, method, path, body, mime string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Host = cfg.Pilot.hosts[role]
				if method == "POST" {
					r.Header.Set("Origin", "http://"+r.Host)
					r.Header.Set("Content-Type", mime)
				}
				w := httptest.NewRecorder()
				if role == pilotEditor {
					e.ui.Config.Handler.ServeHTTP(w, r)
				} else {
					appProxy("http://"+r.Host, target, "test", true).ServeHTTP(w, r)
				}
				return w
			}
			path := strings.TrimPrefix(e.apiURL("/changes"), e.ui.URL)
			if w := request(pilotEditor, e.ui.Listener.Addr().String(), "POST", path, string(change), "application/json"); w.Code != 200 {
				t.Fatalf("editor change: %d %s", w.Code, w.Body)
			}
			e.draftApplied()
			e.promote()
			for role, prefix := range map[int]string{pilotPreview: "/draft/", pilotLive: "/prod/"} {
				target := cfg.AppsAddr
				if role == pilotLive {
					target = cfg.ProdAddr
				}
				path := prefix + tc.path
				w := request(role, target, "POST", path, tc.form, "application/x-www-form-urlencoded")
				if w.Code != 303 || w.Header().Get("Location") != tc.location {
					t.Errorf("%s: %d %v %s", path, w.Code, w.Header(), w.Body)
					continue
				}
				next := path[:strings.LastIndex(path, "/")+1] + w.Header().Get("Location")
				if w := request(role, target, "GET", next, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), tc.text) {
					t.Errorf("%s: %d %s", next, w.Code, w.Body)
				}
			}
		})
	}
}

func TestPilotRestart(t *testing.T) {
	vars, _ := pilotEnv(t)
	cfg, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	cfg.AppsAddr, cfg.ProdAddr = freePort(t), freePort(t)
	for _, name := range []string{"Studio", "Other", "Studio"} {
		cfg.ProjectName = name
		a, err := newApp(t.Context(), cfg, "test", nil, defaultRunOptions())
		if err == nil {
			a.close()
		}
		if name == "Other" {
			if err == nil || !strings.Contains(err.Error(), "matching") {
				t.Fatalf("project mismatch: %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	a, err := newApp(t.Context(), cfg, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.store.CreateProject(t.Context(), "Extra")
	a.close()
	if err != nil {
		t.Fatal(err)
	}
	if a, err := newApp(t.Context(), cfg, "test", nil, defaultRunOptions()); err == nil {
		a.close()
		t.Fatal("accepted multiple projects")
	} else if !strings.Contains(err.Error(), "exactly one project") {
		t.Fatal(err)
	}
}

func TestPilotListenerFailureAndCancellation(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	first := freePort(t)
	if err := serveWorkspace(t.Context(), []*http.Server{{Addr: first}, {Addr: busy.Addr().String()}}); err == nil {
		t.Fatal("ignored bind failure")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := serveWorkspace(ctx, []*http.Server{{Addr: first}, {Addr: "127.0.0.1:0"}}); err != nil {
		t.Fatalf("bind rollback or shutdown: %v", err)
	}
}

type pilotTransport struct{ host, password string }

func (p pilotTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = p.host
	r.Header.Set("Authorization", "Bearer "+p.password)
	return http.DefaultTransport.RoundTrip(r)
}

func TestPilotMountedWorkspace(t *testing.T) {
	vars, password := pilotEnv(t)
	vars["SCHEMATIC_EDITOR_ORIGIN"] = "https://editor.example.test"
	vars["SCHEMATIC_PREVIEW_ORIGIN"] = "https://preview.example.test"
	vars["SCHEMATIC_LIVE_ORIGIN"] = "https://live.example.test"
	cfg, err := parsePilot(nil, env(vars))
	if err != nil {
		t.Fatal(err)
	}
	e := newDraftEnvWith(t, func(c *config) {
		cfg.AppsAddr, cfg.ProdAddr, cfg.DataDir, cfg.GoCache = c.AppsAddr, freePort(t), c.DataDir, c.GoCache
		cfg.ingressKey = "test"
		*c = cfg
	})
	p := cfg.Pilot
	access, err := builderaccess.Open(builderaccess.Config{DataDir: cfg.DataDir, EditorOrigin: cfg.EditorURL, PreviewOrigin: cfg.AppsURL, MCPDigest: cfg.mcpDigest})
	if err != nil {
		t.Fatal(err)
	}
	defer access.Close()
	servers := (bindings{":9080", ":9081", ":9082"}).servers(cfg, access, e.ui.Config.Handler)
	editor, preview, live := servers[0].Handler, servers[2].Handler, servers[3].Handler
	check := func(h http.Handler, role int, method, path, auth, origin string, want int, text string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Host = p.hosts[role]
		if auth == "basic" {
			r.SetBasicAuth("builder", password)
		} else if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || !strings.Contains(w.Body.String(), text) {
			t.Fatalf("%s %s: %d want %d containing %q", method, path, w.Code, want, text)
		}
		if w.Header().Get("WWW-Authenticate") != "" {
			t.Fatal("unexpected Basic challenge")
		}
	}
	check(editor, pilotEditor, "GET", "/api/health", "", "", 200, "ok")
	check(editor, pilotEditor, "GET", "/api/links", "basic", "", 401, "")
	check(editor, pilotPreview, "GET", "/api/links", "basic", "", 403, "")
	check(editor, pilotEditor, "POST", "/mcp", "basic", "", 401, "")
	check(editor, pilotEditor, "POST", "/mcp", "", "", 401, "")
	check(editor, pilotEditor, "POST", "/mcp", "Bearer "+password, cfg.AppsURL, 401, "")
	for _, path := range []string{"/api/links", "/mcp/", "/%6dcp"} {
		check(editor, pilotEditor, "GET", path, "Bearer "+password, "", 401, "")
	}
	server := httptest.NewServer(editor)
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "pilot-test", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: pilotTransport{p.hosts[pilotEditor], password}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	e.apply(model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("preview"))})
	e.draftApplied()
	resp, err := http.Get("http://" + cfg.AppsAddr + "/draft/web/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("unguarded private Caddy: %d", resp.StatusCode)
	}
	for _, auth := range []string{"", "basic", "Bearer " + password} {
		check(preview, pilotPreview, "GET", "/draft/web/", auth, "", 303, "")
	}
	check(appProxy(cfg.AppsURL, cfg.AppsAddr, cfg.ingressKey, true), pilotPreview, "GET", "/draft/web/", "", "", 200, "preview")
	check(servers[1].Handler, pilotEditor, "GET", "/api/links", "", "", 404, "")
	check(live, pilotLive, "GET", "/prod/web/", "", "", 404, "")
	e.promote()
	check(live, pilotLive, "GET", "/prod/web/", "", "", 200, "preview")
	for _, path := range []string{"/api/health", "/draft/web/", "/mcp"} {
		check(live, pilotLive, "GET", path, "", "", 404, "")
	}
}

func TestPilotRejectsLegacyPassword(t *testing.T) {
	vars, _ := pilotEnv(t)
	vars["SCHEMATIC_PILOT_PASSWORD_SHA256"] = strings.Repeat("a", 64)
	if err := run(t.Context(), []string{"pilot"}, env(vars)); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("legacy digest: %v", err)
	}
}
