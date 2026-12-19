package caddy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
)

func paramGraph(t *testing.T) compile.ResourceGraph {
	t.Helper()
	route := func(trigger, method, path string) compile.Resource {
		spec, _ := json.Marshal(map[string]string{"pathPrefix": path, "method": method, "logic": "api", "trigger": trigger, "slug": trigger})
		return compile.Resource{Key: "api/http." + trigger, Kind: "route", Owner: "api", Spec: spec}
	}
	return compile.ResourceGraph{Environment: "draft", Resources: []compile.Resource{
		route("one", "GET", "/draft/api/orders/{id}"),
		route("items", "GET", "/draft/api/orders/{order}/items/{n}"),
		route("list", "GET", "/draft/api/orders"),
	}}
}

// Issue #78: a trigger path with {name} segments becomes a Caddy path glob
// that matches exactly one non-empty segment per parameter. Caddy would read
// the braces as placeholders, so none reach the config.
func TestM42ParameterRouteMatchesOneSegment(t *testing.T) {
	opts := testOptions()
	cfg, err := Build(paramGraph(t), opts)
	if err != nil {
		t.Fatal(err)
	}
	text := string(cfg)
	for _, want := range []string{`"/draft/api/orders/?**"`, `"/draft/api/orders/?**/items/?**"`, `"/draft/api/orders"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("config lacks %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, "{id}") || strings.Contains(text, "{order}") {
		t.Fatalf("a parameter reached the config as a placeholder:\n%s", text)
	}
	opts.Domain = "example.test"
	cfg, err = Build(paramGraph(t), opts)
	if err != nil || !strings.Contains(string(cfg), `"/api/orders/?**"`) {
		t.Fatalf("host routing: %v\n%s", err, cfg)
	}
	if _, err := Build(compile.ResourceGraph{Environment: "draft", Resources: []compile.Resource{
		{Key: "api/http.bad", Kind: "route", Owner: "api", Spec: json.RawMessage(`{"pathPrefix":"/draft/api/{id","method":"GET","logic":"api","trigger":"bad"}`)},
	}}, opts); err == nil {
		t.Fatal("a malformed pattern built")
	}
}

func TestM42LiveParameterRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path+" route="+r.Header.Get(HeaderRoute))
	}))
	t.Cleanup(upstream.Close)
	opts := Options{Listen: freeAddr(t), DataDir: t.TempDir(), Upstream: upstream.Listener.Addr().String()}
	s := &Server{}
	for attempt := 1; ; attempt++ {
		cfg, err := Build(paramGraph(t), opts)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Load(cfg); err == nil {
			break
		}
		if attempt == 5 || !strings.Contains(err.Error(), "address already in use") {
			t.Fatal(err)
		}
		opts.Listen = freeAddr(t)
	}
	t.Cleanup(func() { _ = s.Stop() })
	base := "http://" + opts.Listen
	for path, want := range map[string]string{
		"/draft/api/orders/42":         "route=api/http.one",
		"/draft/api/orders/42/items/7": "route=api/http.items",
		"/draft/api/orders":            "route=api/http.list",
	} {
		if code, body, _ := get(t, "GET", base+path, "", nil); code != 200 || body != path+" "+want {
			t.Fatalf("%s: %d %q", path, code, body)
		}
	}
	for _, path := range []string{"/draft/api/orders/", "/draft/api/orders/42/", "/draft/api/orders/42/x", "/draft/api/orders/a/items/"} {
		if code, body, _ := get(t, "GET", base+path, "", nil); code != 404 {
			t.Fatalf("%s: %d %q, want 404", path, code, body)
		}
	}
	if code, _, _ := get(t, "POST", base+"/draft/api/orders/42", "", nil); code != 404 {
		t.Fatalf("wrong method: %d", code)
	}
}
