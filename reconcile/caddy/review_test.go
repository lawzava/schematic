package caddy

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
)

// A client that names the routing headers in Connection must not be able to
// strip them: reverse_proxy removes hop-by-hop headers before the upstream
// sees the request.
func TestM24ForcedHeadersSurviveConnectionTrick(t *testing.T) {
	f := newLive(t, "")
	for _, path := range []string{"/draft/nightly-report/run", "/draft/data/orders"} {
		_, body, _ := get(t, "POST", "http://"+f.addr+path, "", map[string]string{
			"Connection": "X-Schematic-Environment, X-Schematic-Route",
			// A forged value must not survive either.
			"X-Schematic-Environment": "prod",
		})
		if !strings.Contains(body, "env=draft route=") || strings.HasSuffix(body, "route=") {
			t.Fatalf("%s: routing headers stripped or forged: %q", path, body)
		}
	}
}

// Config values reach the frontend byte for byte, whatever braces and
// backslashes they contain; Caddy's placeholder replacer must not touch them.
func TestM24ConfigJSONRoundTrip(t *testing.T) {
	f := newLive(t, "")
	values := map[string]string{
		"PUBLIC_API": `a\}b {x} \{ } { \\ \\} {http.request.host} "q" <&> end\`,
		"FEATURE":    `{`,
	}
	load := func(v map[string]string) string {
		t.Helper()
		f.opts.SiteConfig = func(string, string) map[string]string { return v }
		cfg, err := BuildAll(f.opts, f.graphs...)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.server.Load(cfg); err != nil {
			t.Fatal(err)
		}
		_, body, _ := get(t, "GET", "http://"+f.addr+"/draft/shop/config.json", "", nil)
		return body
	}
	body := load(values)
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("invalid JSON %q: %v", body, err)
	}
	if !maps.Equal(got, values) {
		t.Fatalf("config.json changed values:\n got %q\nwant %q", got, values)
	}
	if body = load(map[string]string{"PUBLIC_API": "", "FEATURE": ""}); body != `{"FEATURE":"","PUBLIC_API":""}` {
		t.Fatalf("empty values: %q", body)
	}
}

// Caddy is process-global, so ownership is too: a Server that did not start
// the instance cannot reload or stop it.
func TestM24SingleOwner(t *testing.T) {
	f := newLive(t, "")
	a := f.server
	b := &Server{}
	cfg, err := BuildAll(f.opts, f.graphs...)
	if err != nil {
		t.Fatal(err)
	}
	other, err := BuildAll(Options{Listen: freeAddr(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Load(other); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("b.Load = %v, want ErrNotOwner", err)
	}
	if err := b.Stop(); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("b.Stop = %v, want ErrNotOwner", err)
	}
	if err := b.Start(Options{Listen: freeAddr(t)}); !errors.Is(err, ErrRunning) {
		t.Fatalf("b.Start = %v, want ErrRunning", err)
	}
	// a is unaffected: still serving, and an equal reload is still a no-op.
	if code, _, _ := get(t, "GET", "http://"+f.addr+"/draft/shop/", "", nil); code != 200 {
		t.Fatalf("a stopped serving: %d", code)
	}
	before := a.loads
	if err := a.Load(cfg); err != nil || a.loads != before {
		t.Fatalf("a.Load equal config: %v, loads %d -> %d", err, before, a.loads)
	}
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	// After a stops, b may take over, and now a is the non-owner.
	if err := b.Load(cfg); err != nil {
		t.Fatalf("b.Load after a.Stop: %v", err)
	}
	defer func() { _ = b.Stop() }()
	if err := a.Load(cfg); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("a.Load = %v, want ErrNotOwner", err)
	}
	if code, _, _ := get(t, "GET", "http://"+f.addr+"/draft/shop/", "", nil); code != 200 {
		t.Fatalf("b not serving: %d", code)
	}
}
