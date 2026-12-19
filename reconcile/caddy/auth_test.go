package caddy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
)

func withBinding(g compile.ResourceGraph, owner string) compile.ResourceGraph {
	g.Resources = append(g.Resources, compile.Resource{
		Key: owner + "/identity.e1", Kind: "auth.binding", Owner: owner,
		Spec: json.RawMessage(`{"consumer":"` + owner + `","users":"users1"}`),
	})
	return g
}

// M4.1: a frontend with an identity edge gets <mount>/auth/* to the auth
// upstream. The upstream sees /signin, and Caddy stamps the trusted headers,
// overwriting whatever the client sent.
func TestM41AuthRouteStampsTrustedHeaders(t *testing.T) {
	var seen http.Header
	var path string
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, path = r.Header.Clone(), r.URL.Path
		_, _ = w.Write([]byte("auth ok"))
	}))
	t.Cleanup(auth.Close)
	root := t.TempDir()
	writeSite(t, root, "draft", "the site")
	opts := Options{
		Listen:       freeAddr(t),
		DataDir:      t.TempDir(),
		Upstream:     "127.0.0.1:9", // never dialed
		AuthUpstream: auth.Listener.Addr().String(),
		ConsumerAuth: "auth",
		SiteDir:      func(env, _ string) (string, error) { return filepath.Join(root, env), nil },
		SiteConfig:   func(string, string) map[string]string { return map[string]string{"dataApiBase": "/draft/fe/data"} },
	}
	cfg, err := Build(withBinding(siteGraph(), "fe"), opts)
	if err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Load(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	base := "http://" + opts.Listen

	code, body, _ := get(t, "GET", base+"/draft/fe/auth/me?x=1", "", map[string]string{
		HeaderConsumer: "someone-else", HeaderEnvironment: "prod", HeaderMount: "/evil", HeaderScheme: "https", HeaderClient: "203.0.113.66",
	})
	if code != 200 || body != "auth ok" {
		t.Fatalf("auth route = %d %q", code, body)
	}
	if path != "/me" {
		t.Fatalf("upstream path %q, want /me", path)
	}
	for header, want := range map[string]string{
		HeaderConsumer: "fe", HeaderEnvironment: "draft", HeaderMount: "/draft/fe", HeaderScheme: "http", HeaderClient: "127.0.0.1",
	} {
		if got := seen.Values(header); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %v, want [%s]", header, got, want)
		}
	}
	// A header named in Connection cannot strip a stamped header.
	_, _, _ = get(t, "GET", base+"/draft/fe/auth/me", "", map[string]string{"Connection": HeaderConsumer})
	if seen.Get(HeaderConsumer) != "fe" {
		t.Fatalf("Connection header stripped the consumer: %v", seen)
	}
	// The site and its config still work.
	if code, body, _ := get(t, "GET", base+"/draft/fe/", "", nil); code != 200 || body != "the site" {
		t.Fatalf("site = %d %q", code, body)
	}
}

func TestM41AuthRouteNeedsBindingAndOption(t *testing.T) {
	opts := Options{
		Upstream: "127.0.0.1:9", AuthUpstream: "127.0.0.1:9", ConsumerAuth: "auth",
		SiteDir:    func(string, string) (string, error) { return "/srv", nil },
		SiteConfig: func(string, string) map[string]string { return map[string]string{"dataApiBase": "x"} },
	}
	// No identity edge: no auth route.
	cfg, err := Build(siteGraph(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "reverse_proxy") {
		t.Fatalf("an auth route exists without an identity binding:\n%s", cfg)
	}
	// Binding without the option: off by default.
	opts.ConsumerAuth = ""
	cfg, err = Build(withBinding(siteGraph(), "fe"), opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "reverse_proxy") {
		t.Fatalf("an auth route exists without ConsumerAuth:\n%s", cfg)
	}
	// Option set but no upstream to send to: an error, not a silent hole.
	opts.ConsumerAuth, opts.AuthUpstream = "auth", ""
	if _, err = Build(withBinding(siteGraph(), "fe"), opts); err == nil {
		t.Fatal("missing AuthUpstream accepted")
	}
}

// With a domain the environment prefix is dropped: the cookie path is "/".
func TestM41AuthRouteMountWithDomain(t *testing.T) {
	opts := Options{
		Domain: "example.test", NoTLS: true, AuthUpstream: "127.0.0.1:9", ConsumerAuth: "auth",
		SiteDir:    func(string, string) (string, error) { return "/srv", nil },
		SiteConfig: func(string, string) map[string]string { return map[string]string{"dataApiBase": "x"} },
	}
	cfg, err := Build(withBinding(siteGraph(), "fe"), opts)
	if err != nil {
		t.Fatal(err)
	}
	var parsed any
	if err := json.Unmarshal(cfg, &parsed); err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	if !strings.Contains(s, `"/fe/auth/*"`) || !strings.Contains(s, `"X-Schematic-Mount"`) {
		t.Fatalf("config lacks the auth route:\n%s", s)
	}
}
