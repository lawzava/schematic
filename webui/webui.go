// Package webui embeds the built canvas UI. The dist directory holds a
// tracked placeholder so the server builds without a WASM build. The Docker
// build (and `go run ./tools/dev -out webui/dist`) fills it with index.html,
// main.wasm, wasm.js and their .br/.gz siblings.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// FS returns the embedded UI files with dist as the root.
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err) // dist is a literal, so this cannot happen
	}
	return sub
}
