package kinds_test

import (
	"encoding/json"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
)

// Metadata tests deliberately omit graph context; store tests exercise the
// transaction view and content placement through the operation boundary.
func validateNode(v *kinds.Validator, kind string, version int, config json.RawMessage) error {
	_, err := v.ValidateNode(model.Node{Kind: kind, KindVersion: version, Config: config}, nil)
	return err
}
func validateEdge(v *kinds.Validator, from, to model.PortRef, config json.RawMessage) error {
	// Distinct nodes may have the same kind.
	from.NodeID = "from"
	to.NodeID = "to"
	_, err := v.ValidateEdge(model.Edge{Config: config}, from, to, nil)
	return err
}
