package static

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// hostileCD builds a ZIP that is only a central directory: n one-byte-named
// headers and an end record that declares `declared` entries. With zip64 the
// counts and sizes sit in a zip64 end record. archive/zip reads headers until
// the first bad one, whatever the end record says, and keeps each of them.
func hostileCD(n int, declared uint64, zip64 bool) []byte {
	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	for i := 0; i < n; i++ {
		le(uint32(0x02014b50)) // central directory header
		le(uint16(20))         // version made by
		le(uint16(20))         // version needed
		le(uint16(0))          // flags
		le(uint16(0))          // method: store
		le(uint32(0))          // time, date
		le(uint32(0))          // crc
		le(uint32(0))          // compressed size
		le(uint32(0))          // uncompressed size
		le(uint16(1))          // name length
		le(uint16(0))          // extra length
		le(uint16(0))          // comment length
		le(uint16(0))          // disk
		le(uint16(0))          // internal attributes
		le(uint32(0))          // external attributes
		le(uint32(0))          // local header offset
		b.WriteByte('a')
	}
	cdSize := uint64(b.Len())
	if zip64 {
		rec := uint64(b.Len())
		le(uint32(0x06064b50))
		le(uint64(44))
		le(uint16(45))
		le(uint16(45))
		le(uint32(0))
		le(uint32(0))
		le(declared)
		le(declared)
		le(cdSize)
		le(uint64(0))
		le(uint32(0x07064b50)) // zip64 locator
		le(uint32(0))
		le(rec)
		le(uint32(1))
		le(uint32(0x06054b50))
		le(uint16(0))
		le(uint16(0))
		le(uint16(0xffff))
		le(uint16(0xffff))
		le(uint32(0xffffffff))
		le(uint32(0xffffffff))
		le(uint16(0))
		return b.Bytes()
	}
	le(uint32(0x06054b50))
	le(uint16(0))
	le(uint16(0))
	le(uint16(declared))
	le(uint16(declared))
	le(uint32(cdSize))
	le(uint32(0))
	le(uint16(0))
	return b.Bytes()
}

// allocated runs fn and returns the bytes it allocated on the heap.
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// hostileEntries is far over MaxFiles (10,000): archive/zip would keep one
// File (some hundred bytes) for each before any count check.
const hostileEntries = 200_000

// metadataBudget is what refusing a hostile central directory may allocate:
// far below what keeping hostileEntries headers costs (tens of MB).
const metadataBudget = 8 << 20

// Review F1: an upload whose central directory holds more entries than the
// deploy accepts is refused before archive/zip allocates them, whether the
// end record is honest, lies about the count, or is a zip64 record.
func TestM13SaveUploadHostileCentralDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"honest count", hostileCD(hostileEntries, hostileEntries, false)},
		{"lying count", hostileCD(hostileEntries, 1, false)},
		{"zip64 huge count", hostileCD(3, 1<<40, true)},
		{"zip64 lying count", hostileCD(hostileEntries, 1, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixture(t, nil)
			var err error
			n := allocated(func() { _, err = a.SaveUpload(context.Background(), bytes.NewReader(tc.raw)) })
			t.Logf("%d bytes, allocated %d", len(tc.raw), n)
			if !errors.Is(err, ErrZipLimits) {
				t.Fatalf("err = %v, want ErrZipLimits", err)
			}
			if n > metadataBudget {
				t.Fatalf("refusing allocated %d bytes, budget %d", n, metadataBudget)
			}
			if entries, _ := os.ReadDir(a.opts.ArtifactsDir); len(entries) != 0 {
				t.Fatalf("refused upload left %v", entries)
			}
		})
	}
}

// Review F1, deploy path: a zip upload or release zip planted in the cache is
// unpacked through the same guard.
func TestM13UnpackHostileCentralDirectory(t *testing.T) {
	a := fixture(t, nil)
	name := filepath.Join(t.TempDir(), "hostile.zip")
	if err := os.WriteFile(name, hostileCD(hostileEntries, 1, false), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := allocated(func() { err = a.unpack(context.Background(), f, t.TempDir(), true) })
	t.Logf("allocated %d", n)
	if !errors.Is(err, ErrZipLimits) {
		t.Fatalf("err = %v, want ErrZipLimits", err)
	}
	if n > metadataBudget {
		t.Fatalf("refusing allocated %d bytes, budget %d", n, metadataBudget)
	}
}

// A ZIP at the limit still opens: the guard counts what archive/zip counts.
func TestM13ZipGuardAcceptsAtLimit(t *testing.T) {
	a := fixture(t, func(o *Options) { o.MaxFiles = 5 })
	raw := hostileCD(5, 5, false)
	if _, err := a.SaveUpload(context.Background(), bytes.NewReader(raw)); err != nil {
		t.Fatalf("5 entries at MaxFiles 5: %v", err)
	}
	if _, err := a.SaveUpload(context.Background(), bytes.NewReader(hostileCD(6, 6, false))); !errors.Is(err, ErrZipLimits) {
		t.Fatalf("6 entries at MaxFiles 5: %v", err)
	}
}
