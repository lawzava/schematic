package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// contentTypes covers what the UI build emits. mime.TypeByExtension is the
// fallback, so the server does not depend on the host's mime database for the
// types that matter (a browser refuses application/wasm streaming without it).
var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".wasm": "application/wasm",
	".css":  "text/css; charset=utf-8",
	".json": "application/json",
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
	".txt":  "text/plain; charset=utf-8",
}

// favicon is served for /favicon.ico when the UI files have none: two
// connected blocks on the canvas colors.
const favicon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="6" fill="#2b2b2b"/><rect x="4" y="5" width="12" height="9" rx="2" fill="#efeadc"/><rect x="16" y="18" width="12" height="9" rx="2" fill="#efeadc"/><path d="M16 9.5h6v8.5" fill="none" stroke="#efeadc" stroke-width="2"/></svg>`

// assets serves the UI files. For a request it prefers a precompressed
// sibling (.br, then .gz) the client accepts. Every response carries a strong
// ETag derived from the bytes sent, and Cache-Control: no-cache, so browsers
// revalidate and get 304 for unchanged files. That keeps index.html fresh
// after a deploy without re-downloading a multi-megabyte main.wasm.
type assets struct {
	fsys fs.FS

	mu    sync.Mutex
	etags map[etagKey]string
}

type etagKey struct {
	name    string
	size    int64
	modTime time.Time
}

func newAssets(fsys fs.FS) *assets {
	return &assets{fsys: fsys, etags: map[etagKey]string{}}
}

var encodings = []struct{ token, ext string }{{"br", ".br"}, {"gzip", ".gz"}}

func (a *assets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.fsys == nil {
		http.NotFound(w, r)
		return
	}
	p := path.Clean("/" + r.URL.Path)
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			http.NotFound(w, r)
			return
		}
	}
	if p == "/" || strings.HasSuffix(r.URL.Path, "/") {
		p = path.Join(p, "index.html")
	}
	name := strings.TrimPrefix(p, "/")
	ext := strings.ToLower(path.Ext(name))
	if ext == ".br" || ext == ".gz" { // variants are not addressable
		http.NotFound(w, r)
		return
	}

	st, err := fs.Stat(a.fsys, name)
	if err != nil && name == "favicon.ico" {
		// The UI build has no icon; browsers ask for this one anyway.
		h := w.Header()
		h.Set("Content-Type", "image/svg+xml")
		h.Set("Cache-Control", "public, max-age=86400")
		h.Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(favicon))
		return
	}
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	ct := contentTypes[ext]
	if ct == "" {
		ct = mime.TypeByExtension(ext)
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Vary", "Accept-Encoding")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")

	serveName, serveStat, enc := name, st, ""
	accepted := parseAcceptEncoding(r.Header.Get("Accept-Encoding"))
	for _, c := range encodings {
		if !accepted[c.token] {
			continue
		}
		vs, err := fs.Stat(a.fsys, name+c.ext)
		if err != nil || !vs.Mode().IsRegular() {
			continue
		}
		// On disk, a variant older than its source is stale. Embedded
		// files have no mod time and are always consistent.
		if !vs.ModTime().IsZero() && !st.ModTime().IsZero() && vs.ModTime().Before(st.ModTime()) {
			continue
		}
		serveName, serveStat, enc = name+c.ext, vs, c.token
		break
	}

	etag, err := a.etag(serveName, serveStat)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if enc != "" {
		h.Set("Content-Encoding", enc)
		etag = etag[:len(etag)-1] + "-" + enc + `"`
	}
	h.Set("ETag", etag)

	f, err := a.fsys.Open(serveName)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, "cannot read file", http.StatusInternalServerError)
			return
		}
		rs = bytes.NewReader(data)
	}
	// ServeContent handles HEAD, Range and If-None-Match. Content-Length is
	// the encoded size.
	h.Set("Content-Length", strconv.FormatInt(serveStat.Size(), 10))
	http.ServeContent(w, r, "", serveStat.ModTime(), rs)
}

// etag returns a strong ETag from a SHA-256 of the file. Hashes are cached by
// name, size and mod time.
func (a *assets) etag(name string, st fs.FileInfo) (string, error) {
	key := etagKey{name, st.Size(), st.ModTime()}
	a.mu.Lock()
	if e, ok := a.etags[key]; ok {
		a.mu.Unlock()
		return e, nil
	}
	a.mu.Unlock()

	f, err := a.fsys.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	e := `"` + hex.EncodeToString(sum.Sum(nil)[:12]) + `"`

	a.mu.Lock()
	a.etags[key] = e
	a.mu.Unlock()
	return e, nil
}

// parseAcceptEncoding returns the codings the client accepts (q > 0).
func parseAcceptEncoding(v string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(v, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		if name == "" {
			continue
		}
		ok := true
		for _, f := range fields[1:] {
			if q, found := strings.CutPrefix(strings.TrimSpace(f), "q="); found {
				if x, err := strconv.ParseFloat(q, 64); err == nil && x <= 0 {
					ok = false
				}
			}
		}
		out[name] = ok
	}
	return out
}
