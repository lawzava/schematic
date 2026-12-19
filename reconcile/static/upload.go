package static

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

var (
	// ErrNotZip: the upload is not a ZIP archive that the deploy can open.
	ErrNotZip = errors.New("static: upload is not a ZIP archive")
	// ErrUploadTooLarge: the upload is over MaxUploadBytes.
	ErrUploadTooLarge = errors.New("static: upload size limit exceeded")
)

// Upload is a stored ZIP artifact: ID is the lowercase SHA-256 that a zip
// source names, and Created is false when the same bytes were stored before.
type Upload struct {
	ID      string
	Size    int64
	Created bool
}

// MaxUploadBytes is the largest upload SaveUpload stores: the archive limit,
// so an upload it accepts is never too large to deploy.
func (a *Adapter) MaxUploadBytes() int64 { return a.opts.MaxArchiveBytes }

// SaveUpload stores a ZIP upload in ArtifactsDir under its SHA-256. The name
// comes from the bytes only, never from the caller. The file is written to a
// temporary name, made read-only and renamed into place, so a reader sees a
// complete artifact or none. Storing the same bytes again yields the same ID.
//
// It only checks that the bytes open as a ZIP. The deploy unpacks with its own
// rules (paths, links, file count, expanded size) and verifies the digest.
func (a *Adapter) SaveUpload(ctx context.Context, r io.Reader) (Upload, error) {
	dir := a.opts.ArtifactsDir
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Upload{}, err
	}
	// The dot prefix keeps temporary files apart from artifact names, which
	// are 64 hex digits.
	f, err := os.CreateTemp(dir, ".upload-")
	if err != nil {
		return Upload{}, err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // a no-op once renamed
	defer f.Close()
	h := sha256.New()
	n, err := copyLimited(ctx, io.MultiWriter(f, h), r, a.opts.MaxArchiveBytes)
	if n > a.opts.MaxArchiveBytes {
		return Upload{}, ErrUploadTooLarge
	}
	if err != nil {
		return Upload{}, err
	}
	if err := a.checkZip(ctx, f, n); err != nil {
		return Upload{}, err
	}
	if err := f.Sync(); err != nil {
		return Upload{}, err
	}
	if err := f.Close(); err != nil {
		return Upload{}, err
	}
	if err := os.Chmod(tmp, 0400); err != nil {
		return Upload{}, err
	}
	id := hex.EncodeToString(h.Sum(nil))
	name := filepath.Join(dir, id)
	info, err := os.Lstat(name)
	existed := err == nil && info.Mode().IsRegular()
	// A client that went away stores nothing, even after the last byte.
	if err := ctx.Err(); err != nil {
		return Upload{}, err
	}
	// Rename replaces whatever has the name, a link included, without
	// following it. What was there is never trusted: a file with other bytes
	// under this name is rewritten, and the same bytes again are harmless.
	if err := os.Rename(tmp, name); err != nil {
		return Upload{}, err
	}
	return Upload{ID: id, Size: n, Created: !existed}, nil
}

// checkZip reports ErrNotZip unless f starts with "PK", as the deploy sniffs,
// and opens as a ZIP archive within the deploy's file count (ErrZipLimits).
func (a *Adapter) checkZip(ctx context.Context, f *os.File, size int64) error {
	magic := make([]byte, 2)
	if _, err := f.ReadAt(magic, 0); err != nil || string(magic) != "PK" {
		return ErrNotZip
	}
	_, err := openZip(ctx, f, size, a.opts.MaxFiles)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrZipLimits), ctx.Err() != nil:
		return err
	}
	return ErrNotZip
}
