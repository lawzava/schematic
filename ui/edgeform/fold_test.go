//go:build !js

package edgeform

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

type view struct{ nodes map[string]model.Node }

func (v view) Node(id string) (model.Node, bool) { n, ok := v.nodes[id]; return n, ok }
func (v view) Edges() []model.Edge               { return nil }

// compilerGrants asks the kind validator, which matches edge table names with
// the compiler's own folding, whether a grant of grant names the table.
func compilerGrants(t *testing.T, table, grant string) bool {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"tables": []map[string]string{{"id": "t1", "name": table}}})
	m := view{nodes: map[string]model.Node{
		"web":  {ID: "web", Kind: "frontend", KindVersion: 1, Config: json.RawMessage(`{}`)},
		"data": {ID: "data", Kind: "data", KindVersion: 1, Config: data},
	}}
	cfg, _ := json.Marshal(map[string]any{"tables": []string{grant}})
	_, err := kinds.NewValidator(kinds.New()).ValidateEdge(model.Edge{ID: "e", Config: cfg},
		model.PortRef{NodeID: "web", Kind: "frontend", KindVersion: 1, Port: "data-api"},
		model.PortRef{NodeID: "data", Kind: "data", KindVersion: 1, Port: "data-api"}, m)
	return err == nil
}

// F3: the form matches a granted name to a table exactly as the compiler
// does, ASCII case only: a grant of "s" never checks the box of "ſ" (U+017F),
// and "K" (Kelvin sign) is not "k".
func TestTableMatchingIsTheCompilers(t *testing.T) {
	for _, c := range []struct{ table, grant string }{
		{"orders", "orders"}, {"Orders", "orders"}, {"ORDERS", "Orders"},
		{"ſ", "s"}, {"s", "ſ"}, {"k", "K"}, {"straße", "STRASSE"},
		{"Ä", "ä"}, {"sales.eu", "sales-eu"},
	} {
		want := compilerGrants(t, c.table, c.grant)
		if got := (Draft{Tables: []string{c.grant}}).Granted(c.table); got != want {
			t.Errorf("table %q grant %q: form says %v, compiler says %v", c.table, c.grant, got, want)
		}
		if got := SameTable(c.table, c.grant); got != want {
			t.Errorf("SameTable(%q, %q) = %v, compiler says %v", c.table, c.grant, got, want)
		}
	}
	// A case change under the compiler's folding is no change to save; a
	// Unicode one is.
	d := Draft{Tables: []string{"ſ"}}
	if _, changed := d.Patch(Draft{Tables: []string{"s"}}); !changed {
		t.Error("ſ and s are distinct tables, but the patch saw no change")
	}
}
