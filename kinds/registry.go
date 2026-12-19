package kinds

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/model"
)

// Registry is assembled at startup; do not Register concurrently with reads.
// Its zero value is usable. Returned exports are independent copies.
type Registry struct {
	entries map[string]entry
}

type entry struct {
	palette  PaletteEntry
	parents  []string
	schema   json.RawMessage
	resolved *jsonschema.Resolved
	kind     Kind
}

type PaletteEntry struct {
	ID          string `json:"id"`
	Version     int    `json:"version"`
	DisplayName string `json:"displayName"`
	Layer       Layer  `json:"layer"`
	Ports       []Port `json:"ports"`
}

// SchemaExport is the same config schema for forms, MCP tools, and snapshots.
type SchemaExport struct {
	ID      string          `json:"id"`
	Version int             `json:"version"`
	Schema  json.RawMessage `json:"schema"`
}

func NewRegistry() *Registry { return &Registry{} }

// Register snapshots metadata and schemas so callers cannot mutate exports.
// One current version per kind is supported in MVP 1.
func (r *Registry) Register(k Kind) error {
	if k == nil {
		return fmt.Errorf("Cannot register a nil kind.")
	}
	id := k.ID()
	if _, exists := r.entries[id]; exists {
		return fmt.Errorf("Kind %q is already registered.", id)
	}
	if id == "" || k.Version() < 1 || k.Schema() == nil {
		return fmt.Errorf("Kind %q needs an ID, positive version, and config schema.", id)
	}
	if k.DisplayName() == "" || (k.Layer() != System && k.Layer() != Content) {
		return fmt.Errorf("Kind %q needs a display name and a system or content layer.", id)
	}
	parents := slices.Clone(k.AllowedParents())
	if len(parents) == 0 {
		return fmt.Errorf("Kind %q must declare its allowed parents (empty string for top-level blocks).", id)
	}
	for _, parent := range parents {
		if (k.Layer() == System && parent != "") || (k.Layer() == Content && parent == "") {
			return fmt.Errorf("Kind %q has a parent inconsistent with its %s layer.", id, k.Layer())
		}
	}
	ports := slices.Clone(k.Ports())
	seen := make(map[string]bool)
	for _, p := range ports {
		if p.ID == "" || p.Capability == "" || (p.Direction != Consume && p.Direction != Provide) {
			return fmt.Errorf("Kind %q port %q needs an ID, capability, and consume or provide direction.", id, p.ID)
		}
		if seen[p.ID] {
			return fmt.Errorf("Kind %q has duplicate port %q.", id, p.ID)
		}
		seen[p.ID] = true
	}
	raw, err := json.Marshal(k.Schema())
	if err != nil {
		return fmt.Errorf("Kind %q schema: %w", id, err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return fmt.Errorf("Kind %q schema: %w", id, err)
	}
	if schema.Type != "object" {
		return fmt.Errorf("Kind %q config schema must have type object.", id)
	}
	// A nil Loader rejects remote references without filesystem or network I/O.
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return fmt.Errorf("Kind %q schema: %w", id, err)
	}
	slices.SortFunc(ports, func(a, b Port) int { return cmp.Compare(a.ID, b.ID) })
	slices.Sort(parents)
	if r.entries == nil {
		r.entries = make(map[string]entry)
	}
	r.entries[id] = entry{
		palette: PaletteEntry{id, k.Version(), k.DisplayName(), k.Layer(), ports},
		parents: parents, schema: raw, resolved: resolved, kind: k,
	}
	return nil
}

func (r *Registry) ids() []string {
	ids := make([]string, 0, len(r.entries))
	for id := range r.entries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Palette includes system and content kinds, sorted by ID. Layer and
// ValidateParent let the caller select entries for the current canvas level.
func (r *Registry) Palette() []PaletteEntry {
	out := make([]PaletteEntry, 0, len(r.entries))
	for _, id := range r.ids() {
		p := r.entries[id].palette
		p.Ports = slices.Clone(p.Ports)
		out = append(out, p)
	}
	return out
}

func (r *Registry) Schemas() []SchemaExport {
	out := make([]SchemaExport, 0, len(r.entries))
	for _, id := range r.ids() {
		e := r.entries[id]
		out = append(out, SchemaExport{id, e.palette.Version, slices.Clone(e.schema)})
	}
	return out
}

func (r *Registry) lookup(id string, version int) (entry, error) {
	e, ok := r.entries[id]
	if !ok {
		return entry{}, fmt.Errorf("Unknown kind %q.", id)
	}
	if version != e.palette.Version {
		return entry{}, fmt.Errorf("Kind %q does not support version %d (current version is %d).", id, version, e.palette.Version)
	}
	return e, nil
}

// ValidateParent checks a parent kind, using "" for top-level placement. The
// model adapter checks this inside the change transaction.
func (r *Registry) ValidateParent(id string, version int, parentKind string) error {
	e, err := r.lookup(id, version)
	if err != nil {
		return err
	}
	if !slices.Contains(e.parents, parentKind) {
		return fmt.Errorf("Kind %q cannot be placed under %q.", id, parentKind)
	}
	return nil
}

// Config returns a schema-validated, canonical copy with defaults applied.
// Kind-specific semantic checks run through Validate.
// It never changes the input. The model stores the result with provenance.
func (r *Registry) Config(id string, version int, raw json.RawMessage) (json.RawMessage, error) {
	e, err := r.lookup(id, version)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var cfg map[string]any
	if err := decodeJSON(raw, &cfg); err != nil || cfg == nil {
		return nil, fmt.Errorf("Config for kind %q must be a JSON object.", id)
	}
	if err := applyDefaults(e.resolved.Schema(), cfg); err != nil {
		return nil, fmt.Errorf("Cannot apply defaults for kind %q.", id)
	}
	canonical, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	// The validator's type checker expects encoding/json's standard numeric
	// representation. Keep this validation view separate from stored values.
	var instance map[string]any
	if err := json.Unmarshal(canonical, &instance); err != nil {
		return nil, err
	}
	if err := e.resolved.Validate(instance); err != nil {
		// Schema validators may traverse maps in arbitrary order. Keep the
		// canvas diagnostic deterministic, even with several invalid fields.
		return nil, schemaError(e.resolved.Schema(), instance)
	}
	return canonical, nil
}

// Defaults apply only to explicit object properties and array items, including
// required properties. We do not invent absent objects or select a union branch.
// jsonschema-go validates defaults but its ApplyDefaults intentionally skips
// required properties and array items, which the catalog's forms also need.
func applyDefaults(schema *jsonschema.Schema, value any) error {
	if schema == nil {
		return nil
	}
	switch value := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(schema.Properties))
		for key := range schema.Properties {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			child := schema.Properties[key]
			if _, exists := value[key]; !exists && len(child.Default) != 0 {
				var def any
				if err := decodeJSON(child.Default, &def); err != nil {
					return err
				}
				value[key] = def
			}
			if err := applyDefaults(child, value[key]); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range value {
			if err := applyDefaults(schema.Items, item); err != nil {
				return err
			}
		}
	}
	return nil
}

// Retain the JSON number spelling rather than rounding through float64.
func decodeJSON(raw json.RawMessage, value any) error {
	if !json.Valid(raw) {
		return fmt.Errorf("Invalid JSON.")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(value)
}

// Validate checks config then kind-specific semantics. The adapter also checks placement.
func (r *Registry) Validate(n model.Node, m ModelView) []Problem {
	cfg, err := r.Config(n.Kind, n.KindVersion, n.Config)
	if err != nil {
		if failures, ok := err.(*schemaProblems); ok {
			out := slices.Clone(failures.Problems)
			for i := range out {
				out[i].NodeID = n.ID
			}
			return out
		}
		return []Problem{{NodeID: n.ID, Message: err.Error()}}
	}
	n.Config = cfg
	if m == nil {
		m = emptyModelView{}
	}
	problems := slices.Clone(r.entries[n.Kind].kind.Validate(n, m))
	slices.SortFunc(problems, func(a, b Problem) int {
		if c := cmp.Compare(a.NodeID, b.NodeID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return problems
}
