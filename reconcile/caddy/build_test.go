package caddy

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
)

var update = flag.Bool("update", false, "rewrite golden files")

func loadGraph(t *testing.T, env string) compile.ResourceGraph {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "compile", "testdata", "week-one-"+env+".golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g compile.ResourceGraph
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func testOptions() Options {
	return Options{
		Upstream:    "127.0.0.1:9000",
		DataAPIPath: "/data/",
		SiteDir: func(env, key string) (string, error) {
			return "/srv/sites/" + env + "/" + strings.ReplaceAll(key, "/", "_"), nil
		},
		SiteConfig: func(env, key string) map[string]string {
			return map[string]string{"PUBLIC_API": "https://api.example.test/" + env, "FEATURE": "on {http.request.host}"}
		},
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden.json")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s differs from golden (run with -update to refresh):\n%s", name, got)
	}
}

func TestM24GoldenWeekOne(t *testing.T) {
	draft, prod := loadGraph(t, "draft"), loadGraph(t, "prod")
	withDomain := testOptions()
	withDomain.Domain = "example.test"
	cases := []struct {
		name   string
		opts   Options
		graphs []compile.ResourceGraph
	}{
		{"draft-nodomain", testOptions(), []compile.ResourceGraph{draft}},
		{"prod-nodomain", testOptions(), []compile.ResourceGraph{prod}},
		{"both-nodomain", testOptions(), []compile.ResourceGraph{draft, prod}},
		{"both-domain", withDomain, []compile.ResourceGraph{draft, prod}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := BuildAll(c.opts, c.graphs...)
			if err != nil {
				t.Fatal(err)
			}
			again, err := BuildAll(c.opts, c.graphs...)
			if err != nil || string(again) != string(got) {
				t.Fatalf("build is not deterministic: %v", err)
			}
			golden(t, c.name, got)
		})
	}
}

func TestM24BuildOrderIndependent(t *testing.T) {
	draft, prod := loadGraph(t, "draft"), loadGraph(t, "prod")
	a, err := BuildAll(testOptions(), draft, prod)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildAll(testOptions(), prod, draft)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("graph order changed the config")
	}
}

func TestProdOnlyServerPreservesHostAndTLS(t *testing.T) {
	draft, prod := loadGraph(t, "draft"), loadGraph(t, "prod")
	server := func(opts Options, name string, graphs ...compile.ResourceGraph) string {
		t.Helper()
		cfg, err := BuildAll(opts, graphs...)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Apps struct {
				HTTP struct{ Servers map[string]json.RawMessage }
			}
		}
		if err := json.Unmarshal(cfg, &decoded); err != nil {
			t.Fatal(err)
		}
		return string(decoded.Apps.HTTP.Servers[name])
	}
	for _, noTLS := range []bool{false, true} {
		opts := testOptions()
		opts.Domain, opts.NoTLS = "example.test", noTLS
		private := server(opts, "apps", draft, prod)
		opts.ProdListen = ":9082"
		if got := server(opts, "apps", draft, prod); got != private {
			t.Fatal("adding the prod listener changed private routes or TLS")
		}
		public := server(opts, "prod", draft, prod)
		opts.Listen, opts.ProdListen = opts.ProdListen, ""
		if public == "" || public != server(opts, "apps", prod) {
			t.Fatal("prod server differs from serving the prod graph alone")
		}
	}
	opts := testOptions()
	opts.Domain, opts.ProdListen = "example.test", ":9082"
	if server(opts, "prod", draft) != server(opts, "prod") {
		t.Fatal("draft Host matches changed the empty prod listener")
	}
}

func TestM24BuildSingleEqualsBuildAll(t *testing.T) {
	draft := loadGraph(t, "draft")
	a, err := Build(draft, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildAll(testOptions(), draft)
	if err != nil || string(a) != string(b) {
		t.Fatalf("Build differs from BuildAll: %v", err)
	}
}

func TestM24TLSOffWithoutDomain(t *testing.T) {
	cfg, err := Build(loadGraph(t, "draft"), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	if !strings.Contains(s, `":8081"`) || !strings.Contains(s, `"automatic_https"`) || strings.Contains(s, `"host"`) {
		t.Fatalf("expected :8081, automatic_https disabled and no host matchers:\n%s", s)
	}
	o := testOptions()
	o.Domain = "example.test"
	cfg, err = Build(loadGraph(t, "prod"), o)
	if err != nil {
		t.Fatal(err)
	}
	s = string(cfg)
	if !strings.Contains(s, `":443"`) || strings.Contains(s, `"disable": true`) {
		t.Fatalf("expected TLS on :443 with a domain:\n%s", s)
	}
	o.NoTLS = true
	cfg, err = Build(loadGraph(t, "prod"), o)
	if err != nil {
		t.Fatal(err)
	}
	if s = string(cfg); !strings.Contains(s, `":8081"`) || !strings.Contains(s, `"disable": true`) || !strings.Contains(s, `"example.test"`) {
		t.Fatalf("NoTLS keeps host routing on plain HTTP:\n%s", s)
	}
}

func TestM24BuildErrors(t *testing.T) {
	draft := loadGraph(t, "draft")
	t.Run("duplicate environment", func(t *testing.T) {
		if _, err := BuildAll(testOptions(), draft, draft); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("unknown environment", func(t *testing.T) {
		g := draft
		g.Environment = "staging"
		if _, err := Build(g, testOptions()); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("http route without upstream", func(t *testing.T) {
		o := testOptions()
		o.Upstream = ""
		if _, err := Build(draft, o); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("site without directory func", func(t *testing.T) {
		o := testOptions()
		o.SiteDir = nil
		if _, err := Build(draft, o); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("missing config key", func(t *testing.T) {
		o := testOptions()
		o.SiteConfig = func(string, string) map[string]string { return map[string]string{"PUBLIC_API": "x"} }
		if _, err := Build(draft, o); err == nil || !strings.Contains(err.Error(), "FEATURE") {
			t.Fatalf("expected missing FEATURE error, got %v", err)
		}
	})
	t.Run("route outside its environment prefix with a domain", func(t *testing.T) {
		g := draft
		g.Resources = append([]compile.Resource(nil), draft.Resources...)
		g.Resources = append(g.Resources, compile.Resource{Key: "x/route", Kind: "route", Spec: json.RawMessage(`{"pathPrefix":"/other/","site":"frontend/site"}`)})
		o := testOptions()
		o.Domain = "example.test"
		if _, err := Build(g, o); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestM24PerRouteDomain(t *testing.T) {
	g := loadGraph(t, "prod")
	g.Resources = append([]compile.Resource(nil), g.Resources...)
	for i, r := range g.Resources {
		if r.Key == "frontend/route" {
			g.Resources[i].Spec = json.RawMessage(`{"domain":"shop.example.test","pathPrefix":"/prod/shop/","site":"frontend/site"}`)
		}
	}
	cfg, err := Build(g, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Listen []string
					Routes []struct {
						Match []struct {
							Host []string
							Path []string
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(cfg, &c); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range c.Apps.HTTP.Servers["apps"].Routes {
		for _, m := range r.Match {
			if len(m.Host) == 1 && m.Host[0] == "shop.example.test" && len(m.Path) == 1 && m.Path[0] == "/*" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("site not mounted at the root of its own domain:\n%s", cfg)
	}
	if !strings.Contains(string(cfg), `":443"`) {
		t.Fatalf("a route domain turns TLS on:\n%s", cfg)
	}
}
