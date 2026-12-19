package caddy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
)

// proxies returns every reverse_proxy handler in a Caddy config.
func proxies(t *testing.T, cfg []byte) []map[string]any {
	t.Helper()
	var root any
	if err := json.Unmarshal(cfg, &root); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["handler"] == "reverse_proxy" {
				out = append(out, x)
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(root)
	return out
}

// Issue #67: every route to an upstream (logic triggers, the Data API, the
// per-frontend Data API and auth routes) stamps the per-boot key among the
// headers Caddy forces; without a key nothing changes.
func TestM26UpstreamKeyStampedOnEveryUpstreamRoute(t *testing.T) {
	g := loadGraph(t, "draft")
	for _, r := range g.Resources {
		if r.Kind == "route" && strings.Contains(string(r.Spec), `"site"`) {
			g.Resources = append(g.Resources, compile.Resource{Key: r.Owner + "/auth", Kind: "auth.binding", Owner: r.Owner, Spec: json.RawMessage(`{}`)})
		}
	}
	opts := testOptions()
	opts.ConsumerDataAPI, opts.ConsumerAuth, opts.AuthUpstream = "data", "auth", "127.0.0.1:9001"
	key := strings.Repeat("ab", 32)
	opts.UpstreamKey = key
	cfg, err := Build(g, opts)
	if err != nil {
		t.Fatal(err)
	}
	dials := map[string]int{}
	for _, p := range proxies(t, cfg) {
		dial := p["upstreams"].([]any)[0].(map[string]any)["dial"].(string)
		dials[dial]++
		set := p["headers"].(map[string]any)["request"].(map[string]any)["set"].(map[string]any)
		if got, _ := set[HeaderUpstreamKey].([]any); len(got) != 1 || got[0] != key {
			t.Fatalf("route to %s does not force the upstream key: %v", dial, set)
		}
	}
	if dials[opts.Upstream] < 2 || dials[opts.AuthUpstream] < 1 {
		t.Fatalf("routes per upstream = %v, want logic, Data API and auth routes", dials)
	}

	opts.UpstreamKey = ""
	cfg, err = Build(g, opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), HeaderUpstreamKey) {
		t.Fatal("a config without a key names the key header")
	}
	opts.UpstreamKey = "{http.request.header.X}"
	if _, err := Build(g, opts); err == nil {
		t.Fatal("a key Caddy would expand as a placeholder was accepted")
	}
}

// Issue #67: a route that stamps no consumer (a logic trigger, the
// environment's Data API path) removes a client-supplied one, so no client
// value of a trusted X-Schematic-* header reaches an upstream.
func TestM26ClientConsumerNeverReachesTheUpstream(t *testing.T) {
	var mu sync.Mutex
	var consumer []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		consumer = slices.Clone(r.Header.Values(HeaderConsumer))
		mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(up.Close)
	root := t.TempDir()
	writeSite(t, root, "draft", "the site")
	opts := testOptions()
	opts.Listen, opts.DataDir, opts.Upstream = freeAddr(t), t.TempDir(), up.Listener.Addr().String()
	opts.SiteDir = func(env, _ string) (string, error) { return filepath.Join(root, env), nil }
	cfg, err := Build(loadGraph(t, "draft"), opts)
	if err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Load(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	for _, path := range []string{"/draft/nightly-report/run", "/draft/data/orders"} {
		for _, hdr := range []map[string]string{
			{HeaderConsumer: "someone-else"},
			{HeaderConsumer: "someone-else", "Connection": HeaderConsumer},
		} {
			code, body, _ := get(t, "POST", "http://"+opts.Listen+path, "", hdr)
			mu.Lock()
			got := consumer
			mu.Unlock()
			if code != 200 || body != "ok" || len(got) != 0 {
				t.Fatalf("%s %v = %d %q; upstream saw consumer %q, want none", path, hdr, code, body, got)
			}
		}
	}
}

// Issue #67: a client can neither forge the key nor strip it with the
// Connection trick; the upstream sees exactly Caddy's value.
func TestM26UpstreamKeyCannotBeForgedThroughCaddy(t *testing.T) {
	var mu sync.Mutex
	var seen [][]string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, slices.Clone(r.Header.Values(HeaderUpstreamKey)))
		mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(up.Close)
	auth := httptest.NewServer(up.Config.Handler)
	t.Cleanup(auth.Close)
	root := t.TempDir()
	writeSite(t, root, "draft", "the site")
	key := strings.Repeat("cd", 32)
	opts := Options{
		Listen: freeAddr(t), DataDir: t.TempDir(),
		Upstream: up.Listener.Addr().String(), AuthUpstream: auth.Listener.Addr().String(),
		ConsumerDataAPI: "data", ConsumerAuth: "auth", UpstreamKey: key,
		SiteDir: func(env, _ string) (string, error) { return filepath.Join(root, env), nil },
		SiteConfig: func(string, string) map[string]string {
			return map[string]string{"dataApiBase": "/draft/fe/data"}
		},
	}
	g := siteGraph()
	g.Resources = append(g.Resources, compile.Resource{Key: "fe/auth", Kind: "auth.binding", Owner: "fe", Spec: json.RawMessage(`{}`)})
	cfg, err := Build(g, opts)
	if err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Load(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	base := "http://" + opts.Listen
	for _, path := range []string{"/draft/fe/data/tables/orders", "/draft/fe/auth/me"} {
		for _, hdr := range []map[string]string{
			nil,
			{HeaderUpstreamKey: "forged"},
			{HeaderUpstreamKey: "forged", "Connection": HeaderUpstreamKey},
		} {
			code, body, _ := get(t, "GET", base+path, "", hdr)
			if code != 200 || body != "ok" {
				t.Fatalf("%s %v = %d %q", path, hdr, code, body)
			}
			mu.Lock()
			last := seen[len(seen)-1]
			mu.Unlock()
			if len(last) != 1 || last[0] != key {
				t.Fatalf("%s %v: upstream saw key %q, want Caddy's only", path, hdr, last)
			}
		}
	}
}
