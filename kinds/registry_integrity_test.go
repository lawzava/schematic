package kinds_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

func testDefinition(id string) kinds.Definition {
	return kinds.Definition{KindID: id, KindVersion: 1, Name: "Test kind", KindLayer: kinds.System, Parents: []string{""}, ConfigSchema: &jsonschema.Schema{Type: "object"}}
}

func TestRegistrationRejectsInvalidDefinitions(t *testing.T) {
	tests := []struct {
		name   string
		change func(*kinds.Definition)
	}{
		{"empty-id", func(d *kinds.Definition) { d.KindID = "" }},
		{"version", func(d *kinds.Definition) { d.KindVersion = 0 }},
		{"name", func(d *kinds.Definition) { d.Name = "" }},
		{"layer", func(d *kinds.Definition) { d.KindLayer = "invalid" }},
		{"parents", func(d *kinds.Definition) { d.Parents = nil }},
		{"system-parent", func(d *kinds.Definition) { d.Parents = []string{"logic"} }},
		{"content-parent", func(d *kinds.Definition) { d.KindLayer = kinds.Content }},
		{"port-id", func(d *kinds.Definition) {
			d.PortDefinitions = []kinds.Port{{Capability: "test", Direction: kinds.Provide}}
		}},
		{"capability", func(d *kinds.Definition) { d.PortDefinitions = []kinds.Port{{ID: "test", Direction: kinds.Provide}} }},
		{"direction", func(d *kinds.Definition) {
			d.PortDefinitions = []kinds.Port{{ID: "test", Capability: "test", Direction: "invalid"}}
		}},
		{"duplicate-port", func(d *kinds.Definition) {
			d.PortDefinitions = []kinds.Port{{"p", "test", kinds.Provide}, {"p", "test", kinds.Consume}}
		}},
		{"nil-schema", func(d *kinds.Definition) { d.ConfigSchema = nil }},
		{"non-object", func(d *kinds.Definition) { d.ConfigSchema = &jsonschema.Schema{Type: "string"} }},
		{"invalid-default", func(d *kinds.Definition) {
			d.ConfigSchema.Properties = map[string]*jsonschema.Schema{"name": {Type: "string", Default: json.RawMessage(`42`)}}
		}},
		{"remote-reference", func(d *kinds.Definition) { d.ConfigSchema.Ref = "https://example.invalid/schema" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := kinds.NewRegistry()
			d := testDefinition("test")
			tt.change(&d)
			if err := r.Register(d); err == nil {
				t.Fatal("invalid definition accepted")
			}
			if len(r.Palette()) != 0 || len(r.Schemas()) != 0 {
				t.Fatal("failed registration changed exports")
			}
		})
	}
	r := kinds.NewRegistry()
	if err := r.Register(nil); err == nil {
		t.Fatal("nil kind accepted")
	}
	if err := r.Register(testDefinition("test")); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(testDefinition("test")); err == nil {
		t.Fatal("duplicate kind replaced existing registration")
	}
}

func TestDeterministicIndependentExports(t *testing.T) {
	r := kinds.NewRegistry()
	d := testDefinition("z.test")
	d.PortDefinitions = []kinds.Port{{"z", "z", kinds.Provide}, {"a", "a", kinds.Consume}}
	d.ConfigSchema.Properties = map[string]*jsonschema.Schema{"label": {Type: "string", Default: json.RawMessage(`"original"`)}}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(testDefinition("a.test")); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(r.Schemas())
	paletteBefore, _ := json.Marshal(r.Palette())
	if got := r.Palette(); got[0].ID != "a.test" || got[1].Ports[0].ID != "a" {
		t.Fatalf("unsorted: %+v", got)
	}
	d.ConfigSchema.Properties["label"].Default = json.RawMessage(`"changed"`)
	d.PortDefinitions[0].Capability = "changed"
	d.Parents[0] = "changed"
	palette := r.Palette()
	palette[1].Ports[0].ID = "changed"
	exported := r.Schemas()
	exported[0].Schema[0] = '!'
	after, _ := json.Marshal(r.Schemas())
	paletteAfter, _ := json.Marshal(r.Palette())
	if !bytes.Equal(before, after) || !bytes.Equal(paletteBefore, paletteAfter) {
		t.Fatal("registration input or exported slices changed registry")
	}
	if err := r.ValidateParent("z.test", 1, ""); err != nil {
		t.Fatal(err)
	}
	cfg, err := r.Config("z.test", 1, nil)
	if err != nil || string(cfg) != `{"label":"original"}` {
		t.Fatalf("schema changed: %s, %v", cfg, err)
	}
	for range 20 {
		again, _ := json.Marshal(r.Schemas())
		if !bytes.Equal(before, again) {
			t.Fatal("non-deterministic schemas")
		}
	}
	r2 := kinds.NewRegistry()
	if err := r2.Register(testDefinition("a.test")); err != nil {
		t.Fatal(err)
	}
	d2 := testDefinition("z.test")
	d2.PortDefinitions = []kinds.Port{{"a", "a", kinds.Consume}, {"z", "z", kinds.Provide}}
	d2.ConfigSchema.Properties = map[string]*jsonschema.Schema{"label": {Type: "string", Default: json.RawMessage(`"original"`)}}
	if err := r2.Register(d2); err != nil {
		t.Fatal(err)
	}
	reversed, _ := json.Marshal(r2.Schemas())
	if !bytes.Equal(before, reversed) {
		t.Fatal("registration order changed schemas")
	}
}

func TestValidationProblemOrderAndConfigIsolation(t *testing.T) {
	r := kinds.NewRegistry()
	d := testDefinition("test")
	d.Check = func(n model.Node, _ kinds.ModelView) []kinds.Problem {
		n.Config[0] = '!'
		return []kinds.Problem{{NodeID: "z", Message: "last"}, {NodeID: "a", Message: "second"}, {NodeID: "a", Message: "first"}}
	}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"explicit":false}`)
	got := r.Validate(model.Node{Kind: "test", KindVersion: 1, Config: raw}, nil)
	want := []kinds.Problem{{NodeID: "a", Message: "first"}, {NodeID: "a", Message: "second"}, {NodeID: "z", Message: "last"}}
	if !slices.Equal(got, want) || string(raw) != `{"explicit":false}` {
		t.Fatalf("problems=%+v input=%s", got, raw)
	}
}

func TestMigrateAndMissingRegistry(t *testing.T) {
	d := testDefinition("test")
	raw := json.RawMessage(`{"x":false}`)
	got, err := d.Migrate(1, raw)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("migrate = %s, %v", got, err)
	}
	got[0] = '!'
	if raw[0] != '{' {
		t.Fatal("migration aliased input")
	}
	if _, err := d.Migrate(0, raw); err == nil {
		t.Fatal("unsupported migration succeeded")
	}
	v := kinds.NewValidator(nil)
	if err := validateNode(v, "test", 1, nil); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("node = %v", err)
	}
	if err := validateEdge(v, ref("test", "p"), ref("test", "q"), nil); err == nil {
		t.Fatal("edge without registry accepted")
	}
}

func TestConfigPreservesJSONNumbers(t *testing.T) {
	r := kinds.NewRegistry()
	d := testDefinition("numbers")
	d.ConfigSchema.Properties = map[string]*jsonschema.Schema{
		"default":  {Type: "integer", Default: json.RawMessage(`9007199254740993`)},
		"explicit": {Type: "integer"},
	}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	got, err := r.Config("numbers", 1, json.RawMessage(`{"explicit":9007199254740993}`))
	if err != nil || string(got) != `{"default":9007199254740993,"explicit":9007199254740993}` {
		t.Fatalf("number changed: %s, %v", got, err)
	}
	if _, err := r.Config("numbers", 1, json.RawMessage(`{} {}`)); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

func TestAdapterProvidesEmptyModelView(t *testing.T) {
	r := kinds.NewRegistry()
	d := testDefinition("test")
	d.Check = func(_ model.Node, m kinds.ModelView) []kinds.Problem {
		if m == nil {
			t.Error("model view is nil")
			return nil
		}
		if _, ok := m.Node("missing"); ok {
			t.Error("empty view returned a node")
		}
		return nil
	}
	if err := r.Register(d); err != nil {
		t.Fatal(err)
	}
	if err := validateNode(kinds.NewValidator(r), "test", 1, nil); err != nil {
		t.Fatal(err)
	}
}
