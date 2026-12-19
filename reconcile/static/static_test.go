package static

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

func zipData(t *testing.T, name, body string, mode os.FileMode) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	h := &zip.FileHeader{Name: name, Method: zip.Deflate}
	h.SetMode(mode)
	f, err := w.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func tarData(t *testing.T, name, body string, typ byte) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	h := &tar.Header{Name: name, Mode: 0644, Typeflag: typ, Size: int64(len(body))}
	if typ != tar.TypeReg {
		h.Size = 0
		h.Linkname = "outside"
	}
	if err := w.WriteHeader(h); err != nil {
		t.Fatal(err)
	}
	if h.Size > 0 {
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func fixture(t *testing.T, tweak func(*Options)) *Adapter {
	t.Helper()
	root := t.TempDir()
	o := Options{RootDir: filepath.Join(root, "sites"), ArtifactsDir: filepath.Join(root, "uploads")}
	if tweak != nil {
		tweak(&o)
	}
	if err := os.MkdirAll(o.ArtifactsDir, 0700); err != nil {
		t.Fatal(err)
	}
	a, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
func upload(t *testing.T, a *Adapter, b []byte) string {
	t.Helper()
	sum := sha256.Sum256(b)
	id := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(a.opts.ArtifactsDir, id), b, 0400); err != nil {
		t.Fatal(err)
	}
	return id
}
func site(source map[string]string) compile.Resource {
	b, _ := json.Marshal(map[string]any{"source": source, "configPath": "/config.json", "configKeys": []string{"PUBLIC_API"}})
	return compile.Resource{Key: "front/site", Owner: "front", Kind: "static.site", Spec: b}
}
func deploy(t *testing.T, a *Adapter, r compile.Resource) {
	t.Helper()
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Safe {
		t.Fatalf("plan=%+v", p)
	}
	if err = a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
}
func readSite(t *testing.T, a *Adapter) string {
	t.Helper()
	dir, err := a.SiteDir("draft", "front/site")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestM13UploadByteIdenticalAndNoSourceWrites(t *testing.T) {
	a := fixture(t, nil)
	raw := zipData(t, "index.html", "<html>opaque\x00\xff</html>", 0644)
	id := upload(t, a, raw)
	before, err := os.Stat(filepath.Join(a.opts.ArtifactsDir, id))
	if err != nil {
		t.Fatal(err)
	}
	r := site(map[string]string{"type": "zip", "upload": id})
	deploy(t, a, r)
	if got := readSite(t, a); got != "<html>opaque\x00\xff</html>" {
		t.Fatalf("contents=%q", got)
	}
	after, _ := os.Stat(filepath.Join(a.opts.ArtifactsDir, id))
	got, _ := os.ReadFile(filepath.Join(a.opts.ArtifactsDir, id))
	entries, _ := os.ReadDir(a.opts.ArtifactsDir)
	if !bytes.Equal(got, raw) || !before.ModTime().Equal(after.ModTime()) || len(entries) != 1 {
		t.Fatal("source modified")
	}
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil || len(p.Steps) != 0 {
		t.Fatalf("unchanged: %+v %v", p, err)
	}
	observed, err := a.Observe(context.Background(), "draft")
	if err != nil || len(observed) != 1 {
		t.Fatalf("observe=%+v %v", observed, err)
	}
	var spec struct{ Digest, TreeDigest string }
	if err = json.Unmarshal(observed[0].Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Digest != id || spec.TreeDigest == "" {
		t.Fatalf("digests=%+v", spec)
	}
	// A fresh adapter must recover deployment metadata from disk.
	fresh, err := New(a.opts)
	if err != nil {
		t.Fatal(err)
	}
	if readSite(t, fresh) != readSite(t, a) {
		t.Fatal("restart lost deployment")
	}
	dir, _ := a.SiteDir("draft", "front/site")
	if _, err = os.Stat(filepath.Join(dir, "config.json")); !os.IsNotExist(err) {
		t.Fatal("config was written into artifact")
	}
}
func TestM13ArchiveRejections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		data   []byte
		limits func(*Options)
	}{
		{"zip-slip", zipData(t, "../escape", "x", 0644), nil},
		{"zip-absolute", zipData(t, "/escape", "x", 0644), nil},
		{"zip-windows", zipData(t, `..\escape`, "x", 0644), nil},
		{"zip-nested-slip", zipData(t, "a/../../escape", "x", 0644), nil},
		{"zip-link", zipData(t, "index.html", "outside", os.ModeSymlink|0777), nil},
		{"tar-slip", tarData(t, "../escape", "x", tar.TypeReg), nil},
		{"tar-absolute", tarData(t, "/escape", "x", tar.TypeReg), nil},
		{"tar-windows", tarData(t, `..\escape`, "x", tar.TypeReg), nil},
		{"tar-nested-slip", tarData(t, "a/../../escape", "x", tar.TypeReg), nil},
		{"tar-link", tarData(t, "index.html", "", tar.TypeSymlink), nil},
		{"tar-hardlink", tarData(t, "index.html", "", tar.TypeLink), nil},
		{"tar-char", tarData(t, "special", "", tar.TypeChar), nil},
		{"tar-device", tarData(t, "special", "", tar.TypeBlock), nil},
		{"tar-fifo", tarData(t, "special", "", tar.TypeFifo), nil},
		{"expanded-size", zipData(t, "index.html", "too large", 0644), func(o *Options) { o.MaxBytes = 2 }},
		{"archive-size", zipData(t, "index.html", "x", 0644), func(o *Options) { o.MaxArchiveBytes = 2 }},
		{"tar-size", tarData(t, "index.html", "too large", tar.TypeReg), func(o *Options) { o.MaxBytes = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixture(t, tc.limits)
			outside := outsideTree(t, filepath.Dir(a.opts.RootDir), a.opts.RootDir)
			defer assertRejectedSiteContained(t, a, outside)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(tc.data) }))
			defer srv.Close()
			a.opts.HTTPClient = srv.Client()
			allowTestLoopback(a)
			r := site(map[string]string{"type": "release", "url": srv.URL + "/site.zip"})
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
			if err == nil {
				err = a.Apply(context.Background(), "draft", p, false)
			}
			if err == nil {
				t.Fatal("unsafe archive accepted")
			}
			observed, err := a.Observe(context.Background(), "draft")
			if err != nil || len(observed) != 0 {
				t.Fatalf("published rejected tree: %v %v", observed, err)
			}
		})
	}
}
func TestM13ReleaseAndAtomicSwitch(t *testing.T) {
	for _, format := range []string{"zip", "tar.gz"} {
		t.Run(format, func(t *testing.T) {
			var mu sync.Mutex
			body := zipData(t, "index.html", "old", 0644)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				b := bytes.Clone(body)
				mu.Unlock()
				_, _ = w.Write(b)
			}))
			defer srv.Close()
			a := fixture(t, func(o *Options) { o.HTTPClient = srv.Client() })
			allowTestLoopback(a)
			r := site(map[string]string{"type": "release", "url": srv.URL + "/site." + format})
			deploy(t, a, r)
			stable, _ := a.SiteDir("draft", "front/site")
			mu.Lock()
			if format == "zip" {
				body = zipData(t, "index.html", "new", 0644)
			} else {
				body = tarData(t, "index.html", "new", tar.TypeReg)
			}
			mu.Unlock()
			p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
			if err != nil {
				t.Fatal(err)
			}
			if readSite(t, a) != "old" {
				t.Fatal("Plan changed active tree")
			}
			if err = a.Apply(context.Background(), "draft", p, false); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(stable, "index.html"))
			if err != nil || string(b) != "new" {
				t.Fatalf("stable Caddy root=%q %v", b, err)
			}
			mu.Lock()
			body = zipData(t, "../bad", "bad", 0644)
			mu.Unlock()
			p, err = a.Plan(context.Background(), "draft", []compile.Resource{r})
			if err == nil {
				err = a.Apply(context.Background(), "draft", p, false)
			}
			if err == nil || readSite(t, a) != "new" {
				t.Fatal("failed deploy damaged active tree")
			}
			p, err = a.Plan(context.Background(), "draft", nil)
			if err != nil || len(p.Steps) != 1 || p.Steps[0].Safety != reconcile.Disruptive {
				t.Fatalf("remove=%+v %v", p, err)
			}
			if err = a.Apply(context.Background(), "draft", p, false); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(stable); !os.IsNotExist(err) {
				t.Fatal("removed site still served")
			}
		})
	}
}
func TestM13UploadDigestVerified(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipData(t, "index.html", "original", 0644))
	if err := os.Chmod(filepath.Join(a.opts.ArtifactsDir, id), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.opts.ArtifactsDir, id), zipData(t, "index.html", "modified", 0644), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err == nil {
		err = a.Apply(context.Background(), "draft", p, false)
	}
	if err == nil {
		t.Fatal("digest mismatch accepted")
	}
}
