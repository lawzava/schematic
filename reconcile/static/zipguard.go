package static

import (
	"archive/zip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrZipLimits: the ZIP's central directory has more entries than MaxFiles, or
// more metadata than maxDirEntryBytes per allowed file.
var ErrZipLimits = errors.New("static: zip has too many entries or too much file metadata")

// maxDirEntryBytes is the central directory allowance per allowed file: a
// 46-byte header with a long name, extra fields and a comment. MaxFiles times
// it bounds the metadata archive/zip keeps (10 MB at the default 10,000).
const maxDirEntryBytes = 1024

// ZIP record layout (APPNOTE.TXT 4.3).
const (
	sigDirHeader   = 0x02014b50
	sigDirEnd      = 0x06054b50
	sigDir64Loc    = 0x07064b50
	sigDir64End    = 0x06064b50
	dirHeaderLen   = 46
	dirEndLen      = 22
	dir64LocLen    = 20
	dir64EndLen    = 56
	ctxCheckPeriod = 256
)

// openZip opens a ZIP archive after bounding what archive/zip allocates for
// its central directory. archive/zip keeps one File for every header it reads,
// and it reads headers until the first bad one, whatever count and size the
// end record declares. So the headers are counted here first, from each
// offset archive/zip may start at, and the archive is refused past maxFiles
// entries or maxFiles*maxDirEntryBytes bytes of headers. The count is checked
// again on the opened archive.
func openZip(ctx context.Context, r io.ReaderAt, size int64, maxFiles int) (*zip.Reader, error) {
	end, err := readDirEnd(r, size)
	if err != nil {
		return nil, err
	}
	budget := int64(maxFiles) * maxDirEntryBytes
	if end.records > uint64(maxFiles) || end.size > uint64(budget) {
		return nil, ErrZipLimits
	}
	// archive/zip starts at offset+base, where base is end-size-offset, or
	// at offset itself when a header is there (base 0). Count from both.
	starts := []int64{end.at - int64(end.size), int64(end.offset)}
	for i, start := range starts {
		if i == 1 && start == starts[0] {
			break
		}
		if err := countHeaders(ctx, r, start, size, maxFiles, budget); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	if len(z.File) > maxFiles {
		return nil, ErrZipLimits
	}
	return z, nil
}

// dirEnd is the end of central directory, zip64 values applied.
type dirEnd struct {
	records, size, offset uint64
	at                    int64 // where the (zip64) end record starts
}

// readDirEnd finds the end record as archive/zip does: the last signature in
// the last 1 KiB, else in the last 65 KiB, whose comment fits.
func readDirEnd(r io.ReaderAt, size int64) (dirEnd, error) {
	var buf []byte
	var at int64 = -1
	for i, n := range []int64{1024, 65 * 1024} {
		n = min(n, size)
		buf = make([]byte, n)
		if _, err := r.ReadAt(buf, size-n); err != nil && err != io.EOF {
			return dirEnd{}, err
		}
		if p := findDirEnd(buf); p >= 0 {
			buf, at = buf[p:], size-n+int64(p)
			break
		}
		if i == 1 || n == size {
			return dirEnd{}, zip.ErrFormat
		}
	}
	le := binary.LittleEndian
	d := dirEnd{
		records: uint64(le.Uint16(buf[10:])),
		size:    uint64(le.Uint32(buf[12:])),
		offset:  uint64(le.Uint32(buf[16:])),
		at:      at,
	}
	if d.records == 0xffff || d.size == 0xffffffff || d.offset == 0xffffffff {
		if loc := at - dir64LocLen; loc >= 0 {
			b := make([]byte, dir64LocLen)
			if _, err := r.ReadAt(b, loc); err != nil {
				return dirEnd{}, err
			}
			if le.Uint32(b) == sigDir64Loc && le.Uint32(b[4:]) == 0 && le.Uint32(b[16:]) == 1 {
				p := le.Uint64(b[8:])
				if p > uint64(size) {
					return dirEnd{}, zip.ErrFormat
				}
				e := make([]byte, dir64EndLen)
				if _, err := r.ReadAt(e, int64(p)); err != nil {
					return dirEnd{}, err
				}
				if le.Uint32(e) != sigDir64End {
					return dirEnd{}, zip.ErrFormat
				}
				d = dirEnd{records: le.Uint64(e[32:]), size: le.Uint64(e[40:]), offset: le.Uint64(e[48:]), at: int64(p)}
			}
		}
	}
	if d.size > uint64(size) || d.offset > uint64(size) {
		return dirEnd{}, zip.ErrFormat
	}
	return d, nil
}

func findDirEnd(b []byte) int {
	for i := len(b) - dirEndLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(b[i:]) == sigDirEnd {
			n := int(binary.LittleEndian.Uint16(b[i+dirEndLen-2:]))
			if n+dirEndLen+i > len(b) {
				return -1 // truncated comment, as archive/zip
			}
			return i
		}
	}
	return -1
}

// countHeaders walks the central directory headers from start, as archive/zip
// does, and refuses more than maxFiles of them or more than budget bytes.
func countHeaders(ctx context.Context, r io.ReaderAt, start, size int64, maxFiles int, budget int64) error {
	if start < 0 || start >= size {
		return nil // archive/zip does not start here
	}
	h := make([]byte, dirHeaderLen)
	pos, total := start, int64(0)
	for n := 0; ; n++ {
		if n%ctxCheckPeriod == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if _, err := r.ReadAt(h, pos); err != nil || binary.LittleEndian.Uint32(h) != sigDirHeader {
			return nil // the first bad header ends the directory
		}
		if n+1 > maxFiles {
			return ErrZipLimits
		}
		le := binary.LittleEndian
		l := int64(dirHeaderLen) + int64(le.Uint16(h[28:])) + int64(le.Uint16(h[30:])) + int64(le.Uint16(h[32:]))
		if total += l; total > budget {
			return fmt.Errorf("%w: central directory over %d bytes", ErrZipLimits, budget)
		}
		pos += l
	}
}
