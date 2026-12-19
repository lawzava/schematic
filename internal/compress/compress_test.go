package compress

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

func TestFileWritesDecodableSiblings(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "main.wasm")
	want := bytes.Repeat([]byte("schematic "), 5000)
	if err := os.WriteFile(p, want, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := File(p)
	if err != nil {
		t.Fatal(err)
	}
	if r.Raw != len(want) || r.Gzip <= 0 || r.Gzip >= r.Raw || r.Brotli <= 0 || r.Brotli >= r.Raw {
		t.Fatalf("result = %+v", r)
	}

	gz, err := os.Open(p + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	zr, err := gzip.NewReader(gz)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(zr); !bytes.Equal(got, want) {
		t.Fatal("gzip sibling does not decode to the source")
	}

	brData, err := os.ReadFile(p + ".br")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(brotli.NewReader(bytes.NewReader(brData))); !bytes.Equal(got, want) {
		t.Fatal("brotli sibling does not decode to the source")
	}
}

func TestSiblingsAreNotOlderThanSource(t *testing.T) {
	// The server ignores a variant older than its source, so File must not
	// leave one behind.
	dir := t.TempDir()
	p := filepath.Join(dir, "a.js")
	if err := os.WriteFile(p, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := File(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("two!"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := File(p); err != nil {
		t.Fatal(err)
	}
	src, _ := os.Stat(p)
	for _, ext := range []string{".gz", ".br"} {
		st, err := os.Stat(p + ext)
		if err != nil {
			t.Fatal(err)
		}
		if st.ModTime().Before(src.ModTime()) {
			t.Fatalf("%s is older than the source", ext)
		}
	}
}

func TestDirSkipsAlreadyCompressed(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"index.html": "<p>hi</p>", "wasm.js": "x=1", "main.wasm": "wasm", "icon.png": "png"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	results, err := Dir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 { // html, js, wasm; not png
		t.Fatalf("compressed %d files: %+v", len(results), results)
	}
	// Running twice must not compress the .gz and .br files again.
	if _, err := Dir(dir); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"index.html.gz.gz", "index.html.br.gz", "main.wasm.br.br"} {
		if _, err := os.Stat(filepath.Join(dir, bad)); err == nil {
			t.Fatalf("%s exists", bad)
		}
	}
}
