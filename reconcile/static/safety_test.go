package static

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
)

func TestM13FileCountAndDuplicateLimits(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range []string{"index.html", "extra"} {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	a := fixture(t, func(o *Options) { o.MaxFiles = 1 })
	id := upload(t, a, b.Bytes())
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err == nil {
		err = a.Apply(context.Background(), "draft", p, false)
	}
	if err == nil {
		t.Fatal("file count limit ignored")
	}
	b.Reset()
	z = zip.NewWriter(&b)
	for range 2 {
		f, err := z.Create("index.html")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("same")); err != nil {
			t.Fatal(err)
		}
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	a = fixture(t, nil)
	id = upload(t, a, b.Bytes())
	p, err = a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err == nil {
		err = a.Apply(context.Background(), "draft", p, false)
	}
	if err == nil {
		t.Fatal("duplicate path accepted")
	}
}

func TestM13AtomicSwitchWhileServing(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipData(t, "index.html", "old", 0644))
	deploy(t, a, site(map[string]string{"type": "zip", "upload": id}))
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := range 300 {
		f, err := z.Create(fmt.Sprintf("assets/%03d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(strings.Repeat("asset", 100))); err != nil {
			t.Fatal(err)
		}
	}
	f, err := z.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	id = upload(t, a, b.Bytes())
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := a.SiteDir("draft", "front/site")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		startedOnce := false
		for {
			data, err := os.ReadFile(filepath.Join(dir, "index.html"))
			if err != nil {
				result <- err
				return
			}
			if string(data) != "old" && string(data) != "new" {
				result <- fmt.Errorf("partial file %q", data)
				return
			}
			if !startedOnce {
				close(started)
				startedOnce = true
			}
			select {
			case <-done:
				result <- nil
				return
			default:
			}
		}
	}()
	<-started
	err = a.Apply(context.Background(), "draft", p, false)
	close(done)
	readErr := <-result
	if err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	if readSite(t, a) != "new" {
		t.Fatal("new tree not active")
	}
}
func TestM13DigestAndEnvironmentIsolation(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipData(t, "index.html", "opaque", 0644))
	r := site(map[string]string{"type": "zip", "upload": id})
	deploy(t, a, r)
	dir, _ := a.SiteDir("draft", r.Key)
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	expected := t.TempDir()
	if err := os.WriteFile(filepath.Join(expected, "index.html"), []byte("opaque"), 0600); err != nil {
		t.Fatal(err)
	}
	sourceDigest, err := digestTree(context.Background(), expected)
	if err != nil {
		t.Fatal(err)
	}
	deployedDigest, err := digestTree(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if deployedDigest != sourceDigest {
		t.Fatal("source and deployment tree digests differ")
	}
	p, err := a.Plan(context.Background(), "prod", []compile.Resource{r})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Apply(context.Background(), "draft", p, false); err == nil {
		t.Fatal("cross-environment apply accepted")
	}
	observed, err := a.Observe(context.Background(), "prod")
	if err != nil || len(observed) != 0 {
		t.Fatalf("prod changed: %+v %v", observed, err)
	}
	if _, err = a.SiteDir("../escape", r.Key); err == nil {
		t.Fatal("invalid environment accepted")
	}
	p, err = a.Plan(context.Background(), "draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	deploy(t, a, site(map[string]string{"type": "zip", "upload": upload(t, a, zipData(t, "index.html", "new", 0644))}))
	if err = a.Apply(context.Background(), "draft", p, false); err == nil {
		t.Fatal("stale plan accepted")
	}
}
func TestM13CacheTamperAndPinnedRelease(t *testing.T) {
	raw := tarData(t, "index.html", "pinned", tar.TypeReg)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(raw) }))
	defer srv.Close()
	a := fixture(t, func(o *Options) { o.HTTPClient = srv.Client() })
	allowTestLoopback(a)
	r := site(map[string]string{"type": "release", "url": srv.URL + "/site.tar.gz"})
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil {
		t.Fatal(err)
	}
	// The plan remains usable after the mutable origin disappears.
	srv.Close()
	if err = a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if readSite(t, a) != "pinned" {
		t.Fatal("plan was not pinned")
	}
	var u update
	if err = json.Unmarshal([]byte(p.Steps[0].Detail), &u); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(a.opts.RootDir, "cache", u.Archive), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	// Re-plan on prod through an existing upload to get a current guard, then
	// substitute the corrupted cache into a valid deployment step.
	id := upload(t, a, zipData(t, "index.html", "new", 0644))
	p, err = a.Plan(context.Background(), "prod", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err != nil {
		t.Fatal(err)
	}
	u.Resource = r
	u.Digest = u.Archive
	detail, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	p.Steps[0].Detail = string(detail)
	if err = a.Apply(context.Background(), "prod", p, false); err == nil {
		t.Fatal("corrupted cache accepted")
	}
}
func TestM13ReleaseRejectsInsecureRedirect(t *testing.T) {
	hits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write(zipData(t, "index.html", "unsafe", 0644))
	}))
	defer plain.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/site.zip", http.StatusFound)
	}))
	defer tls.Close()
	a := fixture(t, func(o *Options) { o.HTTPClient = tls.Client() })
	allowTestLoopback(a)
	_, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "release", "url": tls.URL + "/site.zip"})})
	if err == nil || hits != 0 {
		t.Fatalf("insecure redirect followed: error=%v hits=%d", err, hits)
	}
}

func TestM13ConfigChangeDoesNotRewriteArtifact(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipData(t, "index.html", "opaque", 0644))
	r := site(map[string]string{"type": "zip", "upload": id})
	deploy(t, a, r)
	var spec map[string]any
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	spec["configKeys"] = []string{"CHANGED_PUBLIC_API"}
	var err error
	r.Spec, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil || len(p.Steps) != 0 {
		t.Fatalf("unchanged source rewrites artifact: %+v %v", p, err)
	}
}

func TestM13ApplyRefetchesMissingPinnedCache(t *testing.T) {
	a := fixture(t, nil)
	id := upload(t, a, zipData(t, "index.html", "opaque", 0644))
	r := site(map[string]string{"type": "zip", "upload": id})
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{r})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(a.opts.RootDir, "cache", id)); err != nil {
		t.Fatal(err)
	}
	if err = a.Apply(context.Background(), "draft", p, false); err != nil {
		t.Fatal(err)
	}
	if readSite(t, a) != "opaque" {
		t.Fatal("refetched artifact differs")
	}
}
