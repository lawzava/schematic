package caddy

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func writeSite(t *testing.T, root, env, body string) {
	t.Helper()
	dir := filepath.Join(root, env)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// liveFixture starts embedded Caddy on a random loopback port in front of an
// httptest upstream and two static sites.
type liveFixture struct {
	addr     string
	root     string
	upstream *httptest.Server
	release  chan struct{}
	server   *Server
	opts     Options
	graphs   []compile.ResourceGraph
}

func newLive(t *testing.T, domain string) *liveFixture {
	t.Helper()
	f := &liveFixture{addr: freeAddr(t), root: t.TempDir(), release: make(chan struct{}), server: &Server{}}
	writeSite(t, f.root, "draft", "draft site")
	writeSite(t, f.root, "prod", "prod site")
	f.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: first\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-f.release:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "data: second\n\n")
			w.(http.Flusher).Flush()
			return
		}
		_, _ = io.WriteString(w, r.Method+" "+r.URL.Path+" env="+r.Header.Get("X-Schematic-Environment")+" route="+r.Header.Get("X-Schematic-Route"))
	}))
	t.Cleanup(f.upstream.Close)
	f.opts = Options{
		Listen:      f.addr,
		DataDir:     t.TempDir(),
		Domain:      domain,
		NoTLS:       true,
		Upstream:    f.upstream.Listener.Addr().String(),
		DataAPIPath: "/data/",
		SiteDir:     func(env, _ string) (string, error) { return filepath.Join(f.root, env), nil },
		SiteConfig: func(env, _ string) map[string]string {
			return map[string]string{"PUBLIC_API": "https://api.example.test/" + env, "FEATURE": "{http.request.host}"}
		},
	}
	f.graphs = []compile.ResourceGraph{loadGraph(t, "draft"), loadGraph(t, "prod")}
	// freeAddr closes its listener before Caddy binds, so a parallel test
	// process can take the port in between (seen in CI). Retry on a new port.
	for attempt := 1; ; attempt++ {
		cfg, err := BuildAll(f.opts, f.graphs...)
		if err != nil {
			t.Fatal(err)
		}
		err = f.server.Load(cfg)
		if err == nil {
			break
		}
		if attempt == 5 || !strings.Contains(err.Error(), "address already in use") {
			t.Fatal(err)
		}
		f.addr = freeAddr(t)
		f.opts.Listen = f.addr
	}
	t.Cleanup(func() { _ = f.server.Stop() })
	return f
}

// client never follows redirects and never adds Accept-Encoding by itself.
var client = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true},
}

func get(t *testing.T, method, url, host string, header map[string]string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	// A connection accepted while Caddy swaps servers on a reload can be reset
	// once (the old server shares the listener while it shuts down), so retry
	// transport errors a few times. Every request here is idempotent.
	var lastErr error
	for range 5 {
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(20 * time.Millisecond)
			continue
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			lastErr = err
			time.Sleep(20 * time.Millisecond)
			continue
		}
		return resp.StatusCode, string(b), resp.Header
	}
	t.Fatal(lastErr)
	return 0, "", nil
}

func TestM24LivePathPrefixFallback(t *testing.T) {
	f := newLive(t, "")
	base := "http://" + f.addr

	if code, body, _ := get(t, "GET", base+"/draft/shop/", "", nil); code != 200 || body != "draft site" {
		t.Fatalf("draft site: %d %q", code, body)
	}
	if code, body, _ := get(t, "GET", base+"/prod/shop/app.js", "", nil); code != 200 || body != "console.log(1)" {
		t.Fatalf("prod asset: %d %q", code, body)
	}
	if code, body, _ := get(t, "GET", base+"/prod/shop/", "", nil); code != 200 || body != "prod site" {
		t.Fatalf("prod site: %d %q", code, body)
	}
	code, _, h := get(t, "GET", base+"/draft/shop", "", nil)
	if code != 308 || h.Get("Location") != "/draft/shop/" {
		t.Fatalf("missing-slash redirect: %d %q", code, h.Get("Location"))
	}
	code, body, h := get(t, "GET", base+"/draft/shop/config.json", "", nil)
	var cfgJSON map[string]string
	if err := json.Unmarshal([]byte(body), &cfgJSON); err != nil || code != 200 ||
		!strings.HasPrefix(h.Get("Content-Type"), "application/json") ||
		!maps.Equal(cfgJSON, map[string]string{"FEATURE": "{http.request.host}", "PUBLIC_API": "https://api.example.test/draft"}) {
		t.Fatalf("config.json: %d %q %q (%v)", code, h.Get("Content-Type"), body, err)
	}
	if code, body, _ := get(t, "POST", base+"/draft/nightly-report/run", "", nil); code != 200 ||
		body != "POST /draft/nightly-report/run env=draft route=report/http.http" {
		t.Fatalf("proxied logic route: %d %q", code, body)
	}
	if code, body, _ := get(t, "GET", base+"/prod/data/orders", "", nil); code != 200 ||
		!strings.HasPrefix(body, "GET /prod/data/orders env=prod") {
		t.Fatalf("proxied data route: %d %q", code, body)
	}
	// The wrong method on a logic trigger and unknown paths are 404.
	for _, p := range []string{"/draft/nightly-report/run", "/nowhere"} {
		if code, _, _ := get(t, "GET", base+p, "", nil); code != 404 {
			t.Fatalf("GET %s = %d, want 404", p, code)
		}
	}
	// A client cannot forge the routing headers the upstream trusts.
	_, body, _ = get(t, "POST", base+"/draft/nightly-report/run", "", map[string]string{"X-Schematic-Environment": "prod"})
	if !strings.Contains(body, "env=draft") {
		t.Fatalf("client header leaked through: %q", body)
	}
}

func TestM24LiveHostRouting(t *testing.T) {
	f := newLive(t, "example.test")
	base := "http://" + f.addr
	if code, body, _ := get(t, "GET", base+"/shop/", "draft.example.test", nil); code != 200 || body != "draft site" {
		t.Fatalf("draft host: %d %q", code, body)
	}
	if code, body, _ := get(t, "GET", base+"/shop/", "example.test", nil); code != 200 || body != "prod site" {
		t.Fatalf("prod host: %d %q", code, body)
	}
	if code, body, _ := get(t, "POST", base+"/nightly-report/run", "draft.example.test", nil); code != 200 || !strings.Contains(body, "env=draft") {
		t.Fatalf("draft logic route: %d %q", code, body)
	}
	if code, _, _ := get(t, "GET", base+"/shop/", "other.test", nil); code != 404 {
		t.Fatalf("unknown host = %d, want 404", code)
	}
	// Path-prefix URLs do not exist when routing by host.
	if code, _, _ := get(t, "GET", base+"/draft/shop/", "example.test", nil); code != 404 {
		t.Fatalf("prefixed path on prod host = %d, want 404", code)
	}
}

// TestM24SSEStreamsThroughEncoding is the M2.4 oracle: a text/event-stream
// response from the upstream reaches the client event by event, uncompressed,
// even when the client offers gzip.
func TestM24SSEStreamsThroughEncoding(t *testing.T) {
	f := newLive(t, "")
	req, err := http.NewRequest("GET", "http://"+f.addr+"/draft/data/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip, zstd")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("event stream was compressed: %q", enc)
	}
	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if sc.Text() != "" {
				lines <- sc.Text()
			}
		}
		close(lines)
	}()
	select {
	case l := <-lines:
		if l != "data: first" {
			t.Fatalf("first line %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first event was buffered; the upstream is still blocked on the second")
	}
	close(f.release)
	select {
	case l := <-lines:
		if l != "data: second" {
			t.Fatalf("second line %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second event never arrived")
	}
}

func TestM24StaticIsCompressed(t *testing.T) {
	f := newLive(t, "")
	big := strings.Repeat("<p>hello</p>\n", 500)
	writeSite(t, f.root, "draft", big)
	_, _, h := get(t, "GET", "http://"+f.addr+"/draft/shop/", "", map[string]string{"Accept-Encoding": "gzip"})
	if h.Get("Content-Encoding") != "gzip" {
		t.Fatalf("static HTML not gzipped: %v", h)
	}
}

func TestM24ReloadTakesEffect(t *testing.T) {
	f := newLive(t, "")
	url := "http://" + f.addr + "/draft/shop/"
	if _, body, _ := get(t, "GET", url, "", nil); body != "draft site" {
		t.Fatalf("before reload %q", body)
	}
	other := t.TempDir()
	writeSite(t, other, "draft", "second draft")
	f.opts.SiteDir = func(env, _ string) (string, error) {
		if env == "draft" {
			return filepath.Join(other, env), nil
		}
		return filepath.Join(f.root, env), nil
	}
	cfg, err := BuildAll(f.opts, f.graphs...)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.server.Load(cfg); err != nil {
		t.Fatal(err)
	}
	if _, body, _ := get(t, "GET", url, "", nil); body != "second draft" {
		t.Fatalf("after reload %q", body)
	}
	if code, body, _ := get(t, "GET", "http://"+f.addr+"/prod/shop/", "", nil); code != 200 || body != "prod site" {
		t.Fatalf("prod after reload: %d %q", code, body)
	}
}

func TestM24LoadIdempotent(t *testing.T) {
	f := newLive(t, "")
	cfg, err := BuildAll(f.opts, f.graphs...)
	if err != nil {
		t.Fatal(err)
	}
	before := f.server.loads
	if err := f.server.Load(cfg); err != nil {
		t.Fatal(err)
	}
	if f.server.loads != before {
		t.Fatalf("equal config reloaded: %d -> %d", before, f.server.loads)
	}
}

func TestM24StopReleasesPort(t *testing.T) {
	f := newLive(t, "")
	if code, _, _ := get(t, "GET", "http://"+f.addr+"/draft/shop/", "", nil); code != 200 {
		t.Fatalf("not serving: %d", code)
	}
	if err := f.server.Stop(); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", f.addr)
	if err != nil {
		t.Fatalf("port still held after Stop: %v", err)
	}
	_ = l.Close()
	// Stop twice is fine, and the server can start again.
	if err := f.server.Stop(); err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildAll(f.opts, f.graphs...)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.server.Load(cfg); err != nil {
		t.Fatalf("restart after Stop: %v", err)
	}
	if code, _, _ := get(t, "GET", "http://"+f.addr+"/draft/shop/", "", nil); code != 200 {
		t.Fatalf("not serving after restart: %d", code)
	}
}

func TestM24StartServesEmptyConfig(t *testing.T) {
	addr := freeAddr(t)
	s := &Server{}
	opts := Options{Listen: addr, DataDir: t.TempDir()}
	if err := s.Start(opts); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop() }()
	if code, _, _ := get(t, "GET", "http://"+addr+"/", "", nil); code != 404 {
		t.Fatalf("empty config = %d, want 404", code)
	}
	if err := s.Start(opts); err == nil {
		t.Fatal("second Start on a running server must fail")
	}
}
