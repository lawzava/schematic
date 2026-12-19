package kinds_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

var _ model.Validator = (*kinds.Validator)(nil)

func ref(kind, port string) model.PortRef {
	return model.PortRef{NodeID: kind + "-node", Kind: kind, KindVersion: 1, Port: port}
}

func TestEdgeCapabilityAndDirection(t *testing.T) {
	r := kinds.New()
	v := kinds.NewValidator(r)
	for _, fromKind := range r.Palette() {
		for _, from := range fromKind.Ports {
			for _, toKind := range r.Palette() {
				for _, to := range toKind.Ports {
					name := fromKind.ID + "/" + from.ID + "->" + toKind.ID + "/" + to.ID
					t.Run(name, func(t *testing.T) {
						err := validateEdge(v, ref(fromKind.ID, from.ID), ref(toKind.ID, to.ID), nil)
						valid := from.Direction == kinds.Consume && to.Direction == kinds.Provide && from.Capability == to.Capability
						if (err == nil) != valid {
							t.Fatalf("valid=%v error=%v", valid, err)
						}
						if err != nil && (!strings.Contains(err.Error(), from.ID) || !strings.Contains(err.Error(), to.ID)) {
							t.Fatalf("diagnostic lacks port context: %v", err)
						}
					})
				}
			}
		}
	}
}

func TestEdgeRejectionMessages(t *testing.T) {
	v := kinds.NewValidator(kinds.New())
	tests := []struct {
		from, to        model.PortRef
		config, message string
	}{
		// Issue #126: the refusals say which way to link, in canvas words.
		{ref("data", "data-api"), ref("frontend", "data-api"), `{}`, "A link starts at the block that uses the other: drag from Frontend's data-api port to Data's data-api port instead."},
		{ref("frontend", "data-api"), ref("logic", "data-api"), `{}`, "Frontend's data-api port and Logic's data-api port both use data-api, so they cannot be linked. Link each to a block that provides it, such as Data."},
		{ref("users", "events"), ref("integration", "events"), `{}`, "Users' events port and Integration's events port both provide events, so they cannot be linked. Link each from a block that uses it, such as Logic."},
		{ref("frontend", "data-api"), ref("users", "identity"), `{}`, "data-api"},
		{ref("frontend", "missing"), ref("users", "identity"), `{}`, "Unknown port"},
		{ref("frontend", "identity"), ref("users", "missing"), `{}`, "Unknown port"},
		{ref("missing", "identity"), ref("users", "identity"), `{}`, "Unknown kind"},
		{ref("frontend", "identity"), ref("missing", "identity"), `{}`, "Unknown kind"},
		{model.PortRef{Kind: "frontend", KindVersion: 2, Port: "identity"}, ref("users", "identity"), `{}`, "version 2"},
		{ref("frontend", "identity"), model.PortRef{Kind: "users", KindVersion: 2, Port: "identity"}, `{}`, "version 2"},
		{ref("frontend", "identity"), ref("users", "identity"), `[]`, "JSON object"},
		{ref("frontend", "identity"), ref("users", "identity"), `null`, "JSON object"},
		{ref("frontend", "identity"), ref("users", "identity"), `{`, "JSON object"},
		{ref("frontend", "identity"), ref("users", "identity"), `{"mode":"read"}`, "Unknown field"},
	}
	for _, tt := range tests {
		err := validateEdge(v, tt.from, tt.to, json.RawMessage(tt.config))
		if err == nil || !strings.Contains(err.Error(), tt.message) {
			t.Errorf("%+v -> %+v: %v; want %q", tt.from, tt.to, err, tt.message)
		}
	}
	if err := validateEdge(v, ref("logic", "data-api"), ref("data", "data-api"), json.RawMessage(`{"tables":["orders"],"mode":"read"}`)); err != nil {
		t.Error(err)
	}
}
