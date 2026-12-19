package compile

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// StackDef is what one stack version defines: the compiler rules a pinned
// environment keeps, however new the binary is (docs/block-catalog-and-model.md
// section 6.4). Compile(snapshot, stack) produces the output the definition of
// stack.Version gives. A rule that changes the resources of a model belongs in
// a new definition, never in an existing one.
type StackDef struct {
	Version string
	// DraftPathPrefix and ProdPathPrefix are the route prefixes the stack uses
	// when Settings leave them empty.
	DraftPathPrefix string
	ProdPathPrefix  string
}

// The binary's registry. current is the only definition shipped; tests add
// older ones with RegisterForTest. The registry is read-only outside tests, so
// for a given binary Compile stays a function of its inputs.
var (
	stackMu sync.RWMutex
	stacks  = map[string]StackDef{
		StackVersion: {Version: StackVersion, DraftPathPrefix: "/draft", ProdPathPrefix: "/prod"},
	}
)

// Current is the newest stack this binary defines. New environments pin it;
// an environment pinned to an older one is offered it as an upgrade.
func Current() Stack { return Stack{Version: StackVersion} }

// Supported lists the stack versions this binary compiles, sorted.
func Supported() []string {
	stackMu.RLock()
	defer stackMu.RUnlock()
	out := make([]string, 0, len(stacks))
	for v := range stacks {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

// IsSupported says this binary can compile with the stack version.
func IsSupported(version string) bool {
	stackMu.RLock()
	defer stackMu.RUnlock()
	_, ok := stacks[version]
	return ok
}

func lookupStack(version string) (StackDef, bool) {
	stackMu.RLock()
	defer stackMu.RUnlock()
	d, ok := stacks[version]
	return d, ok
}

func unsupportedStack(version string) string {
	return fmt.Sprintf("Unsupported pinned stack version %q. This binary compiles: %s.", version, strings.Join(Supported(), ", "))
}

// RegisterForTest adds an older stack definition until the test ends. Only
// tests call it (see package stacktest); the definition of StackVersion cannot
// be replaced. The registry itself is unexported, so this is the only way to
// change it, and it panics in any binary that is not a test binary: production
// code that calls it fails at once instead of pinning a stack nobody ships.
func RegisterForTest(t interface{ Cleanup(func()) }, d StackDef) {
	// testing.Testing reports whether the binary was built by go test. It
	// reads one flag; importing testing here registers no flags.
	if !testing.Testing() {
		panic("compile: RegisterForTest is for tests only")
	}
	stackMu.Lock()
	defer stackMu.Unlock()
	if d.Version == "" || d.Version == StackVersion {
		panic("compile: RegisterForTest needs a version other than the current stack")
	}
	if _, exists := stacks[d.Version]; exists {
		panic("compile: stack " + d.Version + " is already registered")
	}
	stacks[d.Version] = d
	t.Cleanup(func() {
		stackMu.Lock()
		defer stackMu.Unlock()
		delete(stacks, d.Version)
	})
}
