// Package sdk carries the source of the code node SDK (package
// sdk/schematic) so the platform can place it next to a code node when it
// builds one, with no network and no module download.
package sdk

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"sort"
)

// Version is bumped by hand when the SDK contract changes. The content hash
// below covers every edit anyway; the version makes a bump visible in cache
// keys and docs.
const Version = "1"

//go:embed schematic/schematic.go schematic/host_wasip1.go schematic/host_other.go
var files embed.FS

// Files returns the SDK files by name relative to sdk/schematic.
func Files() map[string][]byte {
	out := map[string][]byte{}
	entries, _ := fs.ReadDir(files, "schematic")
	for _, e := range entries {
		b, _ := files.ReadFile("schematic/" + e.Name())
		out[e.Name()] = b
	}
	return out
}

// Hash is the SHA-256 of the SDK sources, in hex.
func Hash() string {
	all := Files()
	names := make([]string, 0, len(all))
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		h.Write([]byte(n))
		h.Write([]byte{0})
		h.Write(all[n])
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
