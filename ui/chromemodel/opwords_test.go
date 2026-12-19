//go:build !js

// The op list comes from the model package, which does not build for WASM:
// this is a host test.

package chromemodel

import (
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

// Issue #126: every operation the model defines reads as a sentence in the
// timeline ("<actor> <summary>"); none falls back to its raw name ("node
// configure", "ink remove"). The list comes from the model's op registry, so a
// new operation fails here until it has words.
func TestTimelineWordsEveryOpType(t *testing.T) {
	types := append(model.OpTypes(), (model.NodeReplaceConfig{}).Type())
	if len(types) < 15 {
		t.Fatalf("op types = %v", types)
	}
	for _, typ := range types {
		got := (Entry{Type: typ}).Summary()
		if _, ok := opWords[typ]; !ok || got == strings.ReplaceAll(typ, ".", " ") || strings.Contains(got, ".") {
			t.Errorf("Summary(%s) = %q: no sentence for this op", typ, got)
		}
	}
}

// A node.add of a step or a trigger names what was added.
func TestTimelineWordsNodeAddByKind(t *testing.T) {
	for args, want := range map[string]string{
		`{"kind":"data","slug":"shop"}`:                      "added a block",
		`{"kind":"step.code","parent":"l","slug":"calc"}`:    "added a step",
		`{"kind":"trigger.http","parent":"l","slug":"hook"}`: "added a trigger",
		``: "added a block",
	} {
		if got := (Entry{Type: "node.add", Args: []byte(args)}).Summary(); got != want {
			t.Errorf("Summary(node.add %s) = %q, want %q", args, got, want)
		}
	}
}
