//go:build !js

// The canvas UI is Go compiled to WASM (gioui.org/app needs cgo on linux).
// This stub keeps `go build ./...` and `go vet ./...` working on the host.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "ui: build with GOOS=js GOARCH=wasm (see tools/dev)")
	os.Exit(2)
}
