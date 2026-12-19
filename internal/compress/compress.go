// Package compress writes maximum-level .gz and .br siblings for UI files,
// so the server can send them as they are instead of compressing per request.
package compress

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
)

// Result is the outcome for one file.
type Result struct {
	Path   string
	Raw    int
	Gzip   int
	Brotli int
}

func (r Result) String() string {
	return fmt.Sprintf("%s raw=%d gz=%d br=%d", r.Path, r.Raw, r.Gzip, r.Brotli)
}

// compressible lists the extensions worth compressing. Images are already
// compressed.
var compressible = map[string]bool{
	".html": true, ".js": true, ".wasm": true, ".css": true, ".json": true, ".svg": true, ".txt": true,
}

// File writes path+".gz" and path+".br". Both get the source's mod time, so a
// server that distrusts variants older than their source accepts them.
func File(path string) (Result, error) {
	st, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Result{}, err
	}

	var gz bytes.Buffer
	zw, err := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if err != nil {
		return Result{}, err
	}
	if _, err := zw.Write(data); err != nil {
		return Result{}, err
	}
	if err := zw.Close(); err != nil {
		return Result{}, err
	}

	var br bytes.Buffer
	bw := brotli.NewWriterLevel(&br, brotli.BestCompression)
	if _, err := bw.Write(data); err != nil {
		return Result{}, err
	}
	if err := bw.Close(); err != nil {
		return Result{}, err
	}

	for ext, b := range map[string][]byte{".gz": gz.Bytes(), ".br": br.Bytes()} {
		if err := writeAtomic(path+ext, b, st.ModTime()); err != nil {
			return Result{}, err
		}
	}
	return Result{Path: path, Raw: len(data), Gzip: gz.Len(), Brotli: br.Len()}, nil
}

func writeAtomic(path string, data []byte, mod time.Time) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Chtimes(tmp, mod, mod); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Dir compresses every compressible file under dir that is not itself a
// variant.
func Dir(dir string) ([]Result, error) {
	var out []Result
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := strings.ToLower(d.Name())
		if !compressible[filepath.Ext(name)] {
			return nil
		}
		r, err := File(p)
		if err != nil {
			return err
		}
		out = append(out, r)
		return nil
	})
	return out, err
}
