package api

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func uiFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":       {Data: []byte("<html>raw</html>")},
		"index.html.br":    {Data: []byte("BR-INDEX")},
		"index.html.gz":    {Data: []byte("GZ-INDEX")},
		"main.wasm":        {Data: []byte("\x00asm-raw")},
		"main.wasm.gz":     {Data: []byte("GZ-WASM")},
		"wasm.js":          {Data: []byte("console.log(1)")},
		"wasm.js.br":       {Data: []byte("BR-JS")},
		"plain.txt":        {Data: []byte("hello")},
		".secret":          {Data: []byte("nope")},
		"sub/page.html":    {Data: []byte("sub")},
		"orphan.js.br":     {Data: []byte("only compressed")},
		"stale.js":         {Data: []byte("new"), ModTime: time.Unix(2000, 0)},
		"stale.js.br":      {Data: []byte("OLD-BR"), ModTime: time.Unix(1000, 0)},
		"stale.js.gz":      {Data: []byte("OLD-GZ"), ModTime: time.Unix(1000, 0)},
		"favicon.svg":      {Data: []byte("<svg/>")},
		"nested/.hidden":   {Data: []byte("x")},
		"nested/ok.css":    {Data: []byte("a{}")},
		"nested/ok.css.gz": {Data: []byte("GZ-CSS")},
	}
}

func TestStaticEncodingNegotiation(t *testing.T) {
	h := newServer(t, uiFS())
	cases := []struct {
		name, path, ae string
		wantEnc, body  string
		wantType       string
	}{
		{"br preferred", "/", "gzip, br", "br", "BR-INDEX", "text/html; charset=utf-8"},
		{"gzip only", "/", "gzip", "gzip", "GZ-INDEX", "text/html; charset=utf-8"},
		{"identity", "/", "", "", "<html>raw</html>", "text/html; charset=utf-8"},
		{"br refused by q=0", "/", "br;q=0, gzip", "gzip", "GZ-INDEX", "text/html; charset=utf-8"},
		{"explicit index.html", "/index.html", "br", "br", "BR-INDEX", "text/html; charset=utf-8"},
		{"wasm gzip", "/main.wasm", "br, gzip", "gzip", "GZ-WASM", "application/wasm"},
		{"wasm identity", "/main.wasm", "identity", "", "\x00asm-raw", "application/wasm"},
		{"js br", "/wasm.js", "br", "br", "BR-JS", "text/javascript; charset=utf-8"},
		{"js falls back when no gz", "/wasm.js", "gzip", "", "console.log(1)", "text/javascript; charset=utf-8"},
		{"nested css", "/nested/ok.css", "gzip", "gzip", "GZ-CSS", "text/css; charset=utf-8"},
		{"stale variants ignored", "/stale.js", "br, gzip", "", "new", "text/javascript; charset=utf-8"},
		{"svg", "/favicon.svg", "", "", "<svg/>", "image/svg+xml"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := do(h, "GET", c.path, nil, "Accept-Encoding", c.ae)
			if rec.Code != 200 {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := rec.Header().Get("Content-Encoding"); got != c.wantEnc {
				t.Errorf("Content-Encoding = %q, want %q", got, c.wantEnc)
			}
			if got := rec.Body.String(); got != c.body {
				t.Errorf("body = %q, want %q", got, c.body)
			}
			if got := rec.Header().Get("Content-Type"); got != c.wantType {
				t.Errorf("Content-Type = %q, want %q", got, c.wantType)
			}
			if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
				t.Errorf("Vary = %q, want Accept-Encoding", rec.Header().Get("Vary"))
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Error("missing nosniff")
			}
		})
	}
}

func TestStaticCaching(t *testing.T) {
	h := newServer(t, uiFS())
	for _, p := range []string{"/", "/main.wasm"} {
		first := do(h, "GET", p, nil, "Accept-Encoding", "gzip")
		etag := first.Header().Get("ETag")
		if etag == "" || !strings.HasPrefix(etag, `"`) {
			t.Fatalf("%s: ETag = %q", p, etag)
		}
		cc := first.Header().Get("Cache-Control")
		if !strings.Contains(cc, "no-cache") || strings.Contains(cc, "max-age=") && !strings.Contains(cc, "max-age=0") {
			t.Fatalf("%s: Cache-Control = %q; assets must revalidate", p, cc)
		}
		again := do(h, "GET", p, nil, "Accept-Encoding", "gzip", "If-None-Match", etag)
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
			t.Fatalf("%s: revalidation = %d with %d body bytes", p, again.Code, again.Body.Len())
		}
		// The same file in another encoding is another representation.
		other := do(h, "GET", p, nil, "Accept-Encoding", "")
		if other.Header().Get("ETag") == etag {
			t.Fatalf("%s: identity and gzip share ETag %q", p, etag)
		}
		if other := do(h, "GET", p, nil, "Accept-Encoding", "", "If-None-Match", etag); other.Code != 200 {
			t.Fatalf("%s: gzip ETag matched the identity representation", p)
		}
	}
}

func TestStaticETagTracksContent(t *testing.T) {
	m := fstest.MapFS{"index.html": {Data: []byte("one")}}
	h := newServer(t, m)
	e1 := do(h, "GET", "/", nil).Header().Get("ETag")
	m["index.html"] = &fstest.MapFile{Data: []byte("two!")}
	e2 := do(h, "GET", "/", nil).Header().Get("ETag")
	if e1 == "" || e1 == e2 {
		t.Fatalf("ETag did not change with content: %q %q", e1, e2)
	}
}

func TestStaticHeadAndRefusals(t *testing.T) {
	h := newServer(t, uiFS())
	rec := do(h, "HEAD", "/main.wasm", nil, "Accept-Encoding", "gzip")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("HEAD: status=%d body=%d enc=%q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Encoding"))
	}
	for _, p := range []string{
		"/.secret", "/nested/.hidden", "/missing.js", "/sub", "/sub/", "/index.html.br", "/main.wasm.gz",
		"/orphan.js", "/orphan.js.br", "/../etc/passwd", "/%2e%2e/secret", "/nested/",
	} {
		if rec := do(h, "GET", p, nil, "Accept-Encoding", "br, gzip"); rec.Code != 404 && rec.Code != 301 && rec.Code != 307 && rec.Code != 400 {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}

func TestNoUIConfigured(t *testing.T) {
	h := newServer(t, nil)
	if rec := do(h, "GET", "/", nil); rec.Code != 404 {
		t.Fatalf("GET / without UI = %d", rec.Code)
	}
}

// Issue #117: the UI build has no favicon, so the server answers
// /favicon.ico with a small embedded icon instead of a 404 in the console. A
// favicon.ico in the UI files wins.
func TestStaticFaviconFallback(t *testing.T) {
	h := newServer(t, uiFS())
	rec := do(h, "GET", "/favicon.ico", nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(rec.Body.String(), "<svg") {
		t.Fatalf("GET /favicon.ico = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	own := uiFS()
	own["favicon.ico"] = &fstest.MapFile{Data: []byte("ICO")}
	if rec := do(newServer(t, own), "GET", "/favicon.ico", nil); rec.Code != 200 || rec.Body.String() != "ICO" {
		t.Fatalf("own favicon = %d %q", rec.Code, rec.Body.String())
	}
}
