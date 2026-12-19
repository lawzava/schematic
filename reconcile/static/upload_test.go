package static

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lawzava/schematic/compile"
)

// An upload is stored under its SHA-256, read-only, and a zip source naming
// that ID deploys it (issue #64).
func TestM13SaveUploadContentAddressedAndDeploys(t *testing.T) {
	a := fixture(t, nil)
	if err := os.Remove(a.opts.ArtifactsDir); err != nil {
		t.Fatal(err) // the store creates the directory itself
	}
	raw := zipData(t, "index.html", "<p>uploaded</p>", 0644)
	sum := sha256.Sum256(raw)
	want := hex.EncodeToString(sum[:])

	u, err := a.SaveUpload(context.Background(), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != want || u.Size != int64(len(raw)) || !u.Created {
		t.Fatalf("upload = %+v, want id %s size %d created", u, want, len(raw))
	}
	name := filepath.Join(a.opts.ArtifactsDir, want)
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0400 {
		t.Fatalf("artifact mode = %v, want regular 0400", info.Mode())
	}
	if dir, _ := os.Stat(a.opts.ArtifactsDir); dir.Mode().Perm() != 0700 {
		t.Fatalf("artifacts dir mode = %v, want 0700", dir.Mode().Perm())
	}
	if got, _ := os.ReadFile(name); !bytes.Equal(got, raw) {
		t.Fatal("stored bytes differ from the upload")
	}

	// The same bytes again: same ID, nothing new, no temp file left.
	again, err := a.SaveUpload(context.Background(), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != want || again.Size != u.Size || again.Created {
		t.Fatalf("repeat upload = %+v, want same id, created false", again)
	}
	entries, _ := os.ReadDir(a.opts.ArtifactsDir)
	if len(entries) != 1 || entries[0].Name() != want {
		t.Fatalf("artifacts dir = %v, want only %s", entries, want)
	}

	deploy(t, a, site(map[string]string{"type": "zip", "upload": u.ID}))
	if got := readSite(t, a); got != "<p>uploaded</p>" {
		t.Fatalf("served %q", got)
	}
}

// Not a zip, an empty body, and a body over the limit are refused and leave
// nothing behind.
func TestM13SaveUploadRejectsAndCleansUp(t *testing.T) {
	a := fixture(t, func(o *Options) { o.MaxArchiveBytes = 1024 })
	if a.MaxUploadBytes() != 1024 {
		t.Fatalf("MaxUploadBytes = %d", a.MaxUploadBytes())
	}
	// A zip with junk in front opens with archive/zip but is not what the
	// deploy accepts (it sniffs "PK" first).
	prefixed := append([]byte("MZ-not-a-zip-header"), zipData(t, "index.html", "x", 0644)...)
	for name, body := range map[string][]byte{
		"text":     []byte("<html>not a zip</html>"),
		"empty":    nil,
		"pk only":  []byte("PK\x03\x04truncated"),
		"prefixed": prefixed,
	} {
		_, err := a.SaveUpload(context.Background(), bytes.NewReader(body))
		if !errors.Is(err, ErrNotZip) {
			t.Fatalf("%s: err = %v, want ErrNotZip", name, err)
		}
	}
	_, err := a.SaveUpload(context.Background(), bytes.NewReader(make([]byte, 1025)))
	if !errors.Is(err, ErrUploadTooLarge) {
		t.Fatalf("oversize: err = %v, want ErrUploadTooLarge", err)
	}
	entries, _ := os.ReadDir(a.opts.ArtifactsDir)
	if len(entries) != 0 {
		t.Fatalf("artifacts dir not empty after refusals: %v", entries)
	}
}

// A planted symlink at an artifact's name is replaced, never followed: the
// stored file is the uploaded bytes and the link target is untouched.
func TestM13SaveUploadReplacesPlantedLink(t *testing.T) {
	a := fixture(t, nil)
	raw := zipData(t, "index.html", "real", 0644)
	sum := sha256.Sum256(raw)
	id := hex.EncodeToString(sum[:])
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(a.opts.ArtifactsDir, id)); err != nil {
		t.Fatal(err)
	}
	u, err := a.SaveUpload(context.Background(), bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !u.Created {
		t.Fatal("a link is not a stored artifact: created must be true")
	}
	info, _ := os.Lstat(filepath.Join(a.opts.ArtifactsDir, id))
	if !info.Mode().IsRegular() {
		t.Fatalf("artifact is %v, want a regular file", info.Mode())
	}
	if got, _ := os.ReadFile(outside); string(got) != "keep" {
		t.Fatalf("link target changed: %q", got)
	}
	p, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "zip", "upload": id})})
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("plan = %+v %v", p, err)
	}
}

// Review: two simultaneous uploads of the same bytes both succeed with one
// ID and leave one artifact and no temporary file.
func TestM13SaveUploadConcurrentIdentical(t *testing.T) {
	a := fixture(t, nil)
	raw := zipData(t, "index.html", "same", 0644)
	const n = 8
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			u, err := a.SaveUpload(context.Background(), bytes.NewReader(raw))
			ids[i], errs[i] = u.ID, err
		}()
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("upload %d = %q %v, want %q", i, ids[i], errs[i], ids[0])
		}
	}
	entries, _ := os.ReadDir(a.opts.ArtifactsDir)
	if len(entries) != 1 || entries[0].Name() != ids[0] {
		t.Fatalf("artifacts = %v", entries)
	}
	if got, _ := os.ReadFile(filepath.Join(a.opts.ArtifactsDir, ids[0])); !bytes.Equal(got, raw) {
		t.Fatal("stored bytes differ")
	}
}

// Review: a file at the digest name with other bytes is never trusted. The
// upload rewrites it with the uploaded bytes, and the deploy serves them.
func TestM13SaveUploadRewritesWrongContent(t *testing.T) {
	a := fixture(t, nil)
	raw := zipData(t, "index.html", "right", 0644)
	sum := sha256.Sum256(raw)
	id := hex.EncodeToString(sum[:])
	name := filepath.Join(a.opts.ArtifactsDir, id)
	if err := os.WriteFile(name, zipData(t, "index.html", "wrong", 0644), 0400); err != nil {
		t.Fatal(err)
	}
	u, err := a.SaveUpload(context.Background(), bytes.NewReader(raw))
	if err != nil || u.ID != id {
		t.Fatalf("upload = %+v %v", u, err)
	}
	if got, _ := os.ReadFile(name); !bytes.Equal(got, raw) {
		t.Fatal("the wrong bytes were kept")
	}
	if info, _ := os.Lstat(name); info.Mode().Perm() != 0400 {
		t.Fatalf("mode = %v", info.Mode())
	}
	deploy(t, a, site(map[string]string{"type": "zip", "upload": id}))
	if got := readSite(t, a); got != "right" {
		t.Fatalf("served %q", got)
	}
}

// cancelAfter is a body that cancels the request after its first read.
type cancelAfter struct {
	r      io.Reader
	cancel context.CancelFunc
	reads  int
}

func (c *cancelAfter) Read(p []byte) (int, error) {
	c.reads++
	if c.reads == 2 {
		c.cancel()
	}
	if len(p) > 1024 {
		p = p[:1024]
	}
	return c.r.Read(p)
}

// Review: a cancelled upload (the client went away) stores nothing and
// leaves no temporary file, whether it is cut during the copy or after it.
func TestM13SaveUploadCancelledLeavesNoTemp(t *testing.T) {
	a := fixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := &cancelAfter{r: bytes.NewReader(zipData(t, "index.html", strings.Repeat("x", 64<<10), 0644)), cancel: cancel}
	if _, err := a.SaveUpload(ctx, body); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	done, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if _, err := a.SaveUpload(done, bytes.NewReader(nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled before validation: err = %v, want context.Canceled", err)
	}
	if entries, _ := os.ReadDir(a.opts.ArtifactsDir); len(entries) != 0 {
		t.Fatalf("cancelled uploads left %v", entries)
	}
}
