//go:build !js

package proj

import (
	"testing"

	"github.com/lawzava/schematic/kinds"
)

// The UI has no palette endpoint yet, so it carries two small tables: the
// port-to-capability map and the kind display names. They must agree with
// the registry, which is the single source (block-catalog section 9).
func TestTablesMatchRegistry(t *testing.T) {
	for _, k := range kinds.New().Palette() {
		if got := KindLabel(k.ID); got != k.DisplayName {
			t.Errorf("KindLabel(%q) = %q, registry says %q", k.ID, got, k.DisplayName)
		}
		for _, p := range k.Ports {
			if got := Capability(p.ID); got != p.Capability {
				t.Errorf("kind %s port %s: Capability = %q, registry says %q", k.ID, p.ID, got, p.Capability)
			}
		}
	}
}
