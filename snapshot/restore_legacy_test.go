package snapshot_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// Review F3 and F5 of issue #115: a restore (model.ApplyReplacement) of a
// snapshot that holds a step calling a block without an edge succeeds into an
// empty project: the M6 edit-time check does not apply to a replacement, and
// the executor refuses such a call when it runs. The other checks keep their
// behavior on main (since #77 and #110): a replacement with an expression
// that does not compile, or with two HTTP triggers that match the same path,
// is refused. No runtime layer refuses overlapping routes (Caddy orders them
// by resource key), so that check must stay.
func TestM8RestoresALegacySnapshotIntoAnEmptyProject(t *testing.T) {
	for name, tc := range map[string]struct {
		children []model.NodeAdd
		refused  string // "" when the restore succeeds
	}{
		// M6 (#115): a step that calls a block without an edge.
		"call without edge": {children: []model.NodeAdd{{Kind: "step.call", Slug: "load", Config: json.RawMessage(`{"target":"data","action":"list","table":"orders"}`)}}},
		// #77: an expression that does not compile.
		"bad expression": {children: []model.NodeAdd{{Kind: "step.map", Slug: "shape", Config: json.RawMessage(`{"fields":{"total":"input.("}}`)}},
			refused: "/fields/total: invalid expression at 1:6"},
		// #110: two HTTP triggers of one block that match the same path.
		"overlapping triggers": {children: []model.NodeAdd{
			{Kind: "trigger.http", Slug: "a", Config: json.RawMessage(`{"method":"GET","path":"/items/{id}"}`)},
			{Kind: "trigger.http", Slug: "b", Config: json.RawMessage(`{"method":"GET","path":"/items/all"}`)},
		}, refused: "two HTTP triggers of one logic block with the same method cannot match the same path"},
	} {
		children := tc.children
		t.Run(name, func(t *testing.T) {
			// Stored with the kind schemas but without the change checks,
			// like a model an older binary wrote.
			src := newEnv(t, nodeOnly{kinds.NewValidator(kinds.New())})
			res := src.apply(
				model.NodeAdd{Kind: "data", Slug: "data", Config: json.RawMessage(`{"tables":[{"id":"t-orders","name":"orders","columns":[{"id":"c-id","name":"id","type":"text"}]}]}`)},
				model.NodeAdd{Kind: "logic", Slug: "report"},
			)
			ops := []model.Op{}
			for _, c := range children {
				c.Parent = res.IDs[1]
				ops = append(ops, c)
			}
			src.apply(ops...)
			g := src.generation("draft")
			dir := writeTree(t, src.export(g))

			dst := catalogEnv(t)
			_, err := restoreDir(t, dst, dir)
			if tc.refused != "" {
				if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("restore = %v, want refused with %q", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("restore into an empty project: %v", err)
			}
			if dst.hash() != g.SemanticHash {
				t.Fatal("restore did not give the generation")
			}
		})
	}
}

// nodeOnly validates and normalizes nodes and edges with the kind registry,
// and runs no change-wide checks (it is no model.ChangeValidator).
type nodeOnly struct{ v *kinds.Validator }

func (n nodeOnly) ValidateNode(node model.Node, m model.ModelView) (json.RawMessage, error) {
	return n.v.ValidateNode(node, m)
}
func (n nodeOnly) ValidateEdge(e model.Edge, from, to model.PortRef, m model.ModelView) (json.RawMessage, error) {
	return n.v.ValidateEdge(e, from, to, m)
}
