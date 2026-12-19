// Package stacktest registers the test-only older stack that M5 tests use: a
// stack whose compiled output differs from the current one in one resource
// detail (the default route prefixes). Production code never imports it.
package stacktest

import "github.com/lawzava/schematic/compile"

// Old is the version of the test-only older stack.
const Old = "mvp2-v0"

// Register makes the older stack compile until the test ends and returns it as
// a pinned Stack. Tests must not run in parallel with other users of the
// registry.
func Register(t interface{ Cleanup(func()) }) compile.Stack {
	compile.RegisterForTest(t, compile.StackDef{Version: Old, DraftPathPrefix: "/preview", ProdPathPrefix: "/live"})
	return compile.Stack{Version: Old}
}
