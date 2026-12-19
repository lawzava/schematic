// Command compress writes .gz and .br siblings for the UI files in each
// directory given, e.g. in the Docker build: go run ./tools/compress webui/dist
package main

import (
	"fmt"
	"os"

	"github.com/lawzava/schematic/internal/compress"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: compress <dir>...")
		os.Exit(2)
	}
	for _, dir := range os.Args[1:] {
		results, err := compress.Dir(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "compress:", err)
			os.Exit(1)
		}
		for _, r := range results {
			fmt.Println(r)
		}
	}
}
