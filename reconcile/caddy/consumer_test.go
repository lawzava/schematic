package caddy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
)

// siteGraph is one frontend block "fe" at /draft/fe/ with a static site.
func siteGraph() compile.ResourceGraph {
	return compile.ResourceGraph{
		ProjectID: "p", Environment: "draft", StackVersion: compile.StackVersion,
		Resources: []compile.Resource{
			{Key: "fe/route", Kind: "route", Owner: "fe", Spec: json.RawMessage(`{"pathPrefix":"/draft/fe/","site":"fe/site"}`)},
			{Key: "fe/site", Kind: "static.site", Owner: "fe", Spec: json.RawMessage(`{"configPath":"/config.json","configKeys":["dataApiBase"],"source":{"type":"zip","upload":"` + strings.Repeat("a", 64) + `"}}`)},
		},
		Edges: []compile.Dependency{},
	}
}

// M2.6: the Data API route of a frontend carries that frontend's block ID in
// X-Schematic-Consumer, and the upstream sees paths as /tables/{table}.
func TestM26ConsumerDataAPIRouteStampsTheConsumer(t *testing.T) {
	var seen struct{ path, consumer, env, route string }
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.path, seen.consumer = r.URL.Path, r.Header.Get(HeaderConsumer)
		seen.env, seen.route = r.Header.Get(HeaderEnvironment), r.Header.Get(HeaderRoute)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(up.Close)
	root := t.TempDir()
	writeSite(t, root, "draft", "the site")
	opts := Options{
		Listen:          freeAddr(t),
		DataDir:         t.TempDir(),
		Upstream:        up.Listener.Addr().String(),
		ConsumerDataAPI: "data",
		SiteDir:         func(env, _ string) (string, error) { return filepath.Join(root, env), nil },
		SiteConfig: func(string, string) map[string]string {
			return map[string]string{"dataApiBase": "/draft/fe/data"}
		},
	}
	cfg, err := Build(siteGraph(), opts)
	if err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Load(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	base := "http://" + opts.Listen

	code, body, _ := get(t, "GET", base+"/draft/fe/data/tables/orders?limit=2", "", nil)
	if code != 200 || body != "ok" {
		t.Fatalf("data api = %d %q", code, body)
	}
	if seen.path != "/tables/orders" || seen.consumer != "fe" || seen.env != "draft" || seen.route != "fe/route/data-api" {
		t.Fatalf("upstream saw %+v", seen)
	}

	// A client cannot choose its own consumer.
	_, _, _ = get(t, "GET", base+"/draft/fe/data/tables/orders", "", map[string]string{HeaderConsumer: "someone-else"})
	if seen.consumer != "fe" {
		t.Fatalf("client-supplied consumer reached the upstream: %q", seen.consumer)
	}

	// The site itself and its config still work next to the Data API.
	if code, body, _ := get(t, "GET", base+"/draft/fe/", "", nil); code != 200 || body != "the site" {
		t.Fatalf("site = %d %q", code, body)
	}
	if code, body, _ := get(t, "GET", base+"/draft/fe/config.json", "", nil); code != 200 || !strings.Contains(body, `"dataApiBase":"/draft/fe/data"`) {
		t.Fatalf("config.json = %d %q", code, body)
	}
}

func TestM26ConsumerDataAPIOffByDefault(t *testing.T) {
	opts := Options{
		Upstream:   "127.0.0.1:9",
		SiteDir:    func(string, string) (string, error) { return "/srv", nil },
		SiteConfig: func(string, string) map[string]string { return map[string]string{"dataApiBase": "x"} },
	}
	cfg, err := Build(siteGraph(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "reverse_proxy") {
		t.Fatalf("a Data API route exists without ConsumerDataAPI:\n%s", cfg)
	}
}
