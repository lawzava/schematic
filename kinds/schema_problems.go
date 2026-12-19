package kinds

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

type schemaProblems struct{ Problems []Problem }

func (e *schemaProblems) Error() string { return problemError(e.Problems).Error() }
func pointerPart(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// The upstream validator stops at the first error. Validate each object field
// and array item independently for diagnostics, retaining full-schema validation
// as the acceptance gate (including constraints outside the catalog's subset).
func schemaError(schema *jsonschema.Schema, value any) error {
	var problems []Problem
	var walk func(*jsonschema.Schema, any, string)
	walk = func(s *jsonschema.Schema, v any, path string) {
		if s == nil {
			return
		}
		local := *s
		local.Properties = nil
		local.Items = nil
		local.Required = nil
		local.AdditionalProperties = nil
		resolved, err := local.Resolve(nil)
		if err == nil {
			err = resolved.Validate(v)
		}
		if err != nil {
			problems = append(problems, Problem{Path: path, Message: err.Error()})
		}
		switch v := v.(type) {
		case map[string]any:
			for _, key := range s.Required {
				if _, ok := v[key]; !ok {
					problems = append(problems, Problem{Path: path + "/" + pointerPart(key), Message: "Required field is missing."})
				}
			}
			keys := make([]string, 0, len(v))
			for key := range v {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				child, ok := s.Properties[key]
				if !ok {
					child = s.AdditionalProperties
					if child != nil {
						raw, err := child.MarshalJSON()
						if err == nil && string(raw) == "false" {
							problems = append(problems, Problem{Path: path + "/" + pointerPart(key), Message: "Unknown field."})
							continue
						}
					}
				}
				walk(child, v[key], path+"/"+pointerPart(key))
			}
		case []any:
			for i, item := range v {
				walk(s.Items, item, path+"/"+strconv.Itoa(i))
			}
		}
	}
	walk(schema, value, "")
	if len(problems) == 0 {
		resolved, err := schema.Resolve(nil)
		if err == nil {
			err = resolved.Validate(value)
		}
		if err != nil {
			problems = append(problems, Problem{Message: err.Error()})
		}
	}
	slices.SortFunc(problems, func(a, b Problem) int {
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return &schemaProblems{problems}
}

// EdgeSchemas exports capability configs next to node schemas. No grant
// defaults are supplied: omission preserves the optional scope in section 4.
func (r *Registry) EdgeSchemas() []SchemaExport {
	capabilities := map[string]bool{}
	for _, e := range r.entries {
		for _, p := range e.palette.Ports {
			capabilities[p.Capability] = true
		}
	}
	ids := make([]string, 0, len(capabilities))
	for id := range capabilities {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]SchemaExport, 0, len(ids))
	for _, id := range ids {
		raw, err := edgeSchema(id).MarshalJSON()
		if err != nil {
			panic(fmt.Sprintf("invalid edge schema: %v", err))
		}
		out = append(out, SchemaExport{ID: id, Version: 1, Schema: raw})
	}
	return out
}
func edgeSchema(capability string) *jsonschema.Schema {
	if capability == "data-api" {
		return object(map[string]*jsonschema.Schema{"tables": {Type: "array", Items: text()}, "mode": choice("", "read", "write", "readwrite")})
	}
	return object(nil)
}
