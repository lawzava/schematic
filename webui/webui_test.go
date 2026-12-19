package webui

import (
	"io/fs"
	"testing"
)

// The placeholder keeps `go build` working before a WASM build has filled
// dist. A real build replaces index.html and adds main.wasm and wasm.js.
func TestPlaceholderEmbedded(t *testing.T) {
	data, err := fs.ReadFile(FS(), "index.html")
	if err != nil {
		t.Fatalf("embedded index.html missing: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("embedded index.html is empty")
	}
}
