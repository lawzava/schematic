package static

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// extraction only accepts directories and regular files. Every path is checked
// before creation; exclusive creation also rejects duplicate archive entries.
type extraction struct {
	ctx      context.Context
	root     string
	bytes    int64
	entries  int
	maxBytes int64
	maxFiles int
	names    map[string]bool
}

func (x *extraction) entry(name string, dir bool, mode fs.FileMode, size int64, r io.Reader) error {
	if err := x.ctx.Err(); err != nil {
		return err
	}
	x.entries++
	if x.entries > x.maxFiles {
		return fmt.Errorf("static: file count limit exceeded")
	}
	name = strings.TrimSuffix(name, "/")
	if name == "" || path.IsAbs(name) || strings.ContainsAny(name, "\\:\x00") {
		return fmt.Errorf("static: unsafe archive path")
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return fmt.Errorf("static: unsafe archive path")
		}
	}
	name = path.Clean(name)
	if name == "." && dir {
		return nil
	}
	if name == "." || !fs.ValidPath(name) || x.names[name] {
		return fmt.Errorf("static: invalid or duplicate archive path")
	}
	x.names[name] = true
	target := filepath.Join(x.root, filepath.FromSlash(name))
	if dir {
		return os.MkdirAll(target, 0700)
	}
	if !mode.IsRegular() {
		return fmt.Errorf("static: artifact links and special files are forbidden")
	}
	if size < 0 || size > x.maxBytes-x.bytes {
		return fmt.Errorf("static: expanded size limit exceeded")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := copyLimited(x.ctx, f, r, x.maxBytes-x.bytes)
	closeErr := f.Close()
	x.bytes += n
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n != size {
		return fmt.Errorf("static: archive entry size mismatch")
	}
	return nil
}
func (a *Adapter) unpack(ctx context.Context, f *os.File, dir string, zipOnly bool) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	x := extraction{ctx: ctx, root: dir, maxBytes: a.opts.MaxBytes, maxFiles: a.opts.MaxFiles, names: map[string]bool{}}
	br := bufio.NewReader(f)
	magic, err := br.Peek(4)
	if err != nil {
		return err
	}
	if string(magic[:2]) == "PK" {
		// Bounded before archive/zip keeps the central directory (zipguard.go).
		z, err := openZip(ctx, f, info.Size(), a.opts.MaxFiles)
		if err != nil {
			return err
		}
		for _, entry := range z.File {
			if entry.UncompressedSize64 > uint64(a.opts.MaxBytes) {
				return fmt.Errorf("static: expanded size limit exceeded")
			}
			mode := entry.Mode()
			if !mode.IsRegular() && !mode.IsDir() {
				return fmt.Errorf("static: artifact links and special files are forbidden")
			}
			r, err := entry.Open()
			if err != nil {
				return err
			}
			err = x.entry(entry.Name, mode.IsDir(), mode, int64(entry.UncompressedSize64), r)
			closeErr := r.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		}
		return nil
	}
	if zipOnly {
		return fmt.Errorf("static: upload must be ZIP")
	}
	gz, err := gzip.NewReader(br)
	if err != nil {
		return err
	}
	defer gz.Close()
	// Bound padding, long-name headers, and metadata as well as regular contents.
	// The per-entry allowance covers tar headers and block alignment.
	maxStream := a.opts.MaxBytes + int64(a.opts.MaxFiles)*2048 + 10240
	limited := &io.LimitedReader{R: contextReader{ctx, gz}, N: maxStream + 1}
	tr := tar.NewReader(limited)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return fmt.Errorf("static: artifact links and special files are forbidden")
		}
		if err = x.entry(h.Name, h.Typeflag == tar.TypeDir, h.FileInfo().Mode(), h.Size, tr); err != nil {
			return err
		}
	}
	// Consume the gzip footer too, so truncated or corrupt streams never publish.
	if _, err = io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N <= 0 {
		return fmt.Errorf("static: expanded stream limit exceeded")
	}
	return nil
}

// digestTree hashes sorted relative regular-file paths, lengths, and bytes.
// It excludes container metadata, permissions, timestamps, and injected config.
func digestTree(ctx context.Context, root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("static: non-regular tree entry")
		}
		name, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		fmt.Fprintf(h, "%d:%s:%d:", len(name), name, info.Size())
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(h, contextReader{ctx, f})
		closeErr := f.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
