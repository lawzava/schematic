package kinds_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

func TestM11OneRegistry(t *testing.T) {
	r := kinds.NewRegistry()
	v := kinds.NewValidator(r)
	if err := validateNode(v, "test.widget", 1, json.RawMessage(`{}`)); err == nil {
		t.Fatal("unregistered kind accepted")
	}
	k := kinds.Definition{
		KindID: "test.widget", KindVersion: 1, Name: "Test widget", KindLayer: kinds.System,
		Parents:         []string{""},
		PortDefinitions: []kinds.Port{{ID: "result", Capability: "test-result", Direction: kinds.Provide}},
		ConfigSchema: &jsonschema.Schema{Type: "object", Required: []string{"label"}, Properties: map[string]*jsonschema.Schema{
			"label": {Type: "string", Default: json.RawMessage(`"Untitled"`)},
		}},
		Check: func(n model.Node, _ kinds.ModelView) []kinds.Problem {
			if bytes.Contains(n.Config, []byte(`"blocked"`)) {
				return []kinds.Problem{{NodeID: n.ID, Message: "This widget label is blocked."}}
			}
			return nil
		},
	}
	if err := r.Register(k); err != nil {
		t.Fatal(err)
	}
	palette := r.Palette()
	if len(palette) != 1 || palette[0].ID != "test.widget" || palette[0].DisplayName != "Test widget" || !reflect.DeepEqual(palette[0].Ports, k.PortDefinitions) {
		t.Fatalf("palette = %+v", palette)
	}
	exports := r.Schemas()
	if len(exports) != 1 || exports[0].ID != "test.widget" || exports[0].Version != 1 {
		t.Fatalf("schemas = %+v", exports)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(exports[0].Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["label"].Type != "string" || string(schema.Properties["label"].Default) != `"Untitled"` {
		t.Fatalf("export lost label schema/default: %s", exports[0].Schema)
	}
	if err := validateNode(v, "test.widget", 1, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("defaulted config rejected: %v", err)
	}
	if err := validateNode(v, "test.widget", 1, json.RawMessage(`{"label":42}`)); err == nil {
		t.Fatal("wrong type accepted")
	}
	if err := validateNode(v, "test.widget", 1, json.RawMessage(`{"label":"blocked"}`)); err == nil || err.Error() != "This widget label is blocked." {
		t.Fatalf("custom validation = %v", err)
	}
	if err := validateNode(v, "test.widget", 2, json.RawMessage(`{}`)); err == nil {
		t.Fatal("unsupported version accepted")
	}
	got, err := r.Config("test.widget", 1, json.RawMessage(`{}`))
	if err != nil || string(got) != `{"label":"Untitled"}` {
		t.Fatalf("defaults = %s, %v", got, err)
	}
}
