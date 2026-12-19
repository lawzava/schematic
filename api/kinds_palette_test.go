package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/lawzava/schematic/kinds"
)

func TestKindsPalettePreservesSchemas(t *testing.T) {
	e := newEnv(t)
	registry := kinds.New()
	rec := do(New(Config{Model: e.store, Live: e.live, Registry: registry}), "GET", "/api/kinds", nil)
	var body struct {
		Kinds       []kinds.SchemaExport `json:"kinds"`
		EdgeSchemas []kinds.SchemaExport `json:"edgeSchemas"`
		Palette     []kinds.PaletteEntry `json:"palette"`
	}
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body.Palette, registry.Palette()) {
		t.Fatalf("palette=%+v, want registry palette", body.Palette)
	}
	if !reflect.DeepEqual(body.Kinds, registry.Schemas()) || !reflect.DeepEqual(body.EdgeSchemas, registry.EdgeSchemas()) {
		t.Fatal("existing schema exports changed")
	}
}
