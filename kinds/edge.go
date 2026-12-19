package kinds

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/model"
)

// ValidateEdge accepts only consumer -> provider with identical capabilities.
// Capability schemas constrain grant configuration; the model adapter checks
// graph placement and table existence. Runtime authorization comes later.
func (r *Registry) ValidateEdge(from, to model.PortRef, config json.RawMessage) error {
	start, err := r.port(from)
	if err != nil {
		return err
	}
	end, err := r.port(to)
	if err != nil {
		return err
	}
	connection := fmt.Sprintf("Cannot connect %s.%s to %s.%s", from.Kind, from.Port, to.Kind, to.Port)
	// A link goes from the block that uses something (a consume port) to the
	// block that provides it. The refusals say so in the words of the canvas:
	// kind names and port names, for a person and an agent alike.
	a, b := r.portLabel(from), r.portLabel(to)
	switch {
	case start.Direction != Consume && end.Direction == Consume && start.Capability == end.Capability:
		return fmt.Errorf("A link starts at the block that uses the other: drag from %s to %s instead.", b, a)
	case start.Direction != Consume && end.Direction != Consume && start.Capability == end.Capability:
		return fmt.Errorf("%s and %s both provide %s, so they cannot be linked.%s", a, b, start.Capability, r.suggest(Consume, start.Capability, "Link each from a block that uses it"))
	case start.Direction == Consume && end.Direction == Consume && start.Capability == end.Capability:
		return fmt.Errorf("%s and %s both use %s, so they cannot be linked.%s", a, b, start.Capability, r.suggest(Provide, start.Capability, "Link each to a block that provides it"))
	case start.Capability != end.Capability:
		return fmt.Errorf("%s (%s) cannot be linked to %s (%s): a link joins a port that uses something to a port that provides the same thing.", a, start.Capability, b, end.Capability)
	}
	if len(config) == 0 {
		config = json.RawMessage(`{}`)
	}
	if len(config) != 0 {
		var object map[string]any
		if err := json.Unmarshal(config, &object); err != nil || object == nil {
			return fmt.Errorf("%s: edge config must be a JSON object.", connection)
		}
		schema := edgeSchema(start.Capability)
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return err
		}
		if err := resolved.Validate(object); err != nil {
			return fmt.Errorf("%s: %w", connection, schemaError(schema, object))
		}
	}
	return nil
}

// portLabel names a port as the canvas shows it: "Logic's data-api port".
func (r *Registry) portLabel(ref model.PortRef) string {
	name := ref.Kind
	if e, err := r.lookup(ref.Kind, ref.KindVersion); err == nil {
		name = e.palette.DisplayName
	}
	if strings.HasSuffix(name, "s") {
		return fmt.Sprintf("%s' %s port", name, ref.Port) // Users' events port
	}
	return fmt.Sprintf("%s's %s port", name, ref.Port)
}

// suggest names the kinds with a port of direction and capability: " Link
// each from a block that uses it, such as Logic.", or "" when there is none.
func (r *Registry) suggest(direction Direction, capability, lead string) string {
	var names []string
	for _, p := range r.Palette() {
		for _, port := range p.Ports {
			if port.Direction == direction && port.Capability == capability && !slices.Contains(names, p.DisplayName) {
				names = append(names, p.DisplayName)
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf(" %s, such as %s.", lead, orList(names))
}

func (r *Registry) port(ref model.PortRef) (Port, error) {
	e, err := r.lookup(ref.Kind, ref.KindVersion)
	if err != nil {
		return Port{}, err
	}
	for _, p := range e.palette.Ports {
		if p.ID == ref.Port {
			return p, nil
		}
	}
	return Port{}, fmt.Errorf("Unknown port %q on kind %q.", ref.Port, ref.Kind)
}
