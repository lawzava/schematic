// Command codewarm warms the Go build cache for code nodes. It builds one
// code node that imports the standard library packages nodes commonly use,
// with the same toolchain, flags and environment as the server (it uses
// runtime/code to build), so the wasip1 standard library is already in the
// cache when a user edits their first node. The Docker image runs it at build
// time; without it the first build of a fresh install takes about 13 s.
//
//	codewarm -go /usr/local/go/bin/go -gocache /gocache
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

// source imports the packages a code node is likely to use. Unused blank
// imports still compile the package into the cache.
const source = `package main

import (
	_ "bufio"
	_ "bytes"
	_ "context"
	_ "crypto/hmac"
	_ "crypto/md5"
	_ "crypto/rand"
	_ "crypto/sha1"
	_ "crypto/sha256"
	_ "crypto/sha512"
	_ "encoding/base64"
	_ "encoding/csv"
	_ "encoding/hex"
	_ "encoding/json"
	_ "encoding/xml"
	_ "errors"
	_ "fmt"
	_ "html"
	_ "io"
	_ "maps"
	_ "math"
	_ "math/big"
	_ "math/rand/v2"
	_ "net/mail"
	_ "net/url"
	_ "os"
	_ "path"
	_ "regexp"
	_ "slices"
	_ "sort"
	_ "strconv"
	_ "strings"
	_ "text/template"
	_ "time"
	_ "unicode"
	_ "unicode/utf8"

	"github.com/lawzava/schematic/sdk/schematic"
)

func Run(ctx schematic.Ctx, in struct{}) (struct{}, error) { return struct{}{}, nil }
`

func main() {
	goBin := flag.String("go", "", "go command (default: GOROOT/bin/go, then PATH)")
	goCache := flag.String("gocache", "", "Go build cache to warm (required)")
	flag.Parse()
	if *goCache == "" {
		fmt.Fprintln(os.Stderr, "codewarm: -gocache is required")
		os.Exit(2)
	}
	dir, err := os.MkdirTemp("", "codewarm-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "codewarm:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)
	e, err := code.New(code.Config{Dir: dir, GoBin: *goBin, GoCache: *goCache, Mode: code.ModeInterpreted})
	if err != nil {
		fmt.Fprintln(os.Stderr, "codewarm:", err)
		os.Exit(1)
	}
	defer e.Close()
	for i, name := range []string{"cold build", "warm build"} {
		// A second build with a changed comment shows the warm time.
		src := source + fmt.Sprintf("\n// build %d\n", i)
		start := time.Now()
		m, err := e.Build(context.Background(), src)
		if err != nil {
			fmt.Fprintln(os.Stderr, "codewarm:", err)
			os.Exit(1)
		}
		fmt.Printf("codewarm: %s %v (module %d bytes)\n", name, time.Since(start).Round(time.Millisecond), m.Size)
	}
}
