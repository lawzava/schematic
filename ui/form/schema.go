// Package form is the pure part of the block inspector: the kind schema as a
// tree of form fields, JSON pointer and merge-patch helpers for config edits,
// the model fields the inspector reads from a snapshot (config, notes, field
// sources), the change body the inspector sends, the ordered write queue, and
// the wording of server problems. It does no I/O and no DOM work, so all of
// it is tested on the host; ui/inspector*.go only draws it.
package form

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Kind is how a schema node is edited.
type Kind int

const (
	// JSON is anything the form cannot lay out as controls (an untyped value,
	// an object without declared properties): a text area holding JSON.
	JSON Kind = iota
	String
	Integer
	Number
	Boolean
	Enum
	Object // declared properties
	Array  // Items describes one element
	Map    // free keys, Items describes each value
)

// Field is one node of a kind's config schema.
type Field struct {
	Key   string // property name, "" for the root and for array items
	Path  string // JSON pointer for object properties; "" for the root. Array items carry the array's path plus "/*"
	Title string
	// Description is the schema's description: a hint the inspector shows
	// under the control.
	Description string
	Kind        Kind
	Required    bool
	Options     []string // Enum values, as text
	Default     json.RawMessage
	Min, Max    *float64
	MinLen      int
	Pattern     string
	Props       []*Field // Object, in schema order
	Items       *Field   // Array element or Map value
	// Internal marks a property the form keeps but never shows: the string
	// "id" of a list item, which Skeleton generates and other values refer to.
	Internal bool
}

type orderedProps struct {
	keys []string
	vals map[string]json.RawMessage
}

func (o *orderedProps) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("properties is not an object")
	}
	o.vals = map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		o.keys = append(o.keys, key)
		o.vals[key] = v
	}
	return nil
}

type rawSchema struct {
	Type                 json.RawMessage `json:"type"`
	Properties           orderedProps    `json:"properties"`
	Required             []string        `json:"required"`
	Items                json.RawMessage `json:"items"`
	AdditionalProperties json.RawMessage `json:"additionalProperties"`
	Enum                 []any           `json:"enum"`
	Default              json.RawMessage `json:"default"`
	Minimum              *float64        `json:"minimum"`
	Maximum              *float64        `json:"maximum"`
	MinLength            *int            `json:"minLength"`
	Pattern              string          `json:"pattern"`
	Description          string          `json:"description"`
}

// ParseSchema reads a JSON Schema for a kind's config. The subset is what the
// registry uses: type, properties, required, items, enum, default, minimum,
// maximum, minLength, pattern, description and additionalProperties.
func ParseSchema(b []byte) (*Field, error) {
	root, err := parseField(b, "", "")
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	if root.Kind != Object && root.Kind != JSON {
		return nil, errors.New("schema: config schema is not an object")
	}
	return root, nil
}

func parseField(b []byte, key, path string) (*Field, error) {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		if string(trimmed) == "true" {
			return &Field{Key: key, Path: path, Title: Title(key), Kind: JSON}, nil
		}
		return nil, errors.New("schema is not an object")
	}
	var r rawSchema
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	f := &Field{Key: key, Path: path, Title: Title(key), Description: strings.TrimSpace(r.Description), Default: r.Default, Min: r.Minimum, Max: r.Maximum, Pattern: r.Pattern}
	if r.MinLength != nil {
		f.MinLen = *r.MinLength
	}
	typ := schemaType(r.Type)
	switch {
	case len(r.Enum) > 0:
		f.Kind = Enum
		for _, v := range r.Enum {
			if s, ok := v.(string); ok {
				f.Options = append(f.Options, s)
			} else {
				enc, _ := json.Marshal(v)
				f.Options = append(f.Options, string(enc))
			}
		}
	case typ == "string":
		f.Kind = String
	case typ == "integer":
		f.Kind = Integer
	case typ == "number":
		f.Kind = Number
	case typ == "boolean":
		f.Kind = Boolean
	case typ == "array":
		f.Kind = Array
		f.Items = &Field{Kind: JSON, Path: path + "/*"}
		if len(r.Items) > 0 {
			it, err := parseField(r.Items, "", path+"/*")
			if err != nil {
				return nil, fmt.Errorf("%s items: %w", pathLabel(path), err)
			}
			if it.Kind == Object {
				for _, p := range it.Props {
					// The stable id of a list item: generated, never typed.
					p.Internal = p.Internal || (p.Key == "id" && p.Kind == String)
				}
			}
			f.Items = it
		}
	case typ == "object" || len(r.Properties.keys) > 0:
		if len(r.Properties.keys) > 0 {
			f.Kind = Object
			req := map[string]bool{}
			for _, k := range r.Required {
				req[k] = true
			}
			for _, k := range r.Properties.keys {
				p, err := parseField(r.Properties.vals[k], k, Join(path, k))
				if err != nil {
					return nil, fmt.Errorf("%s: %w", Join(path, k), err)
				}
				p.Required = req[k]
				f.Props = append(f.Props, p)
			}
			sort.SliceStable(f.Props, func(i, j int) bool { return propRank(f.Props[i]) < propRank(f.Props[j]) })
			break
		}
		f.Kind = JSON
		if v := valueSchema(r.AdditionalProperties); v != nil {
			it, err := parseField(v, "", path+"/*")
			if err != nil {
				return nil, fmt.Errorf("%s values: %w", pathLabel(path), err)
			}
			f.Kind, f.Items = Map, it
		}
	default:
		f.Kind = JSON
	}
	return f, nil
}

// propRank orders the controls of an object: a name, then plain values, then
// the stable "id", then nested groups, lists and maps. The registry lists
// properties alphabetically, which would put "access" before "name".
func propRank(p *Field) int {
	switch {
	case p.Key == "name":
		return 0
	case p.Key == "id":
		return 2
	case p.Kind == Object || p.Kind == Array || p.Kind == Map:
		return 3
	}
	return 1
}

func pathLabel(p string) string {
	if p == "" {
		return "config"
	}
	return p
}

// valueSchema returns the schema of the free values of an object, or nil when
// the object has none: additionalProperties absent, false, or {"not":{}}.
func valueSchema(raw json.RawMessage) []byte {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "false" || string(t) == "null" {
		return nil
	}
	if string(t) == "true" {
		return []byte(`{}`)
	}
	var probe struct {
		Not json.RawMessage `json:"not"`
	}
	if json.Unmarshal(t, &probe) == nil && len(probe.Not) > 0 {
		return nil
	}
	return t
}

func schemaType(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		for _, t := range list {
			if t != "null" {
				return t
			}
		}
	}
	return ""
}

// Title makes a label from a property name: "timeoutSeconds" is "Timeout
// seconds", "baseURL" is "Base URL".
func Title(key string) string {
	if key == "" {
		return ""
	}
	var words []string
	var cur []rune
	rs := []rune(key)
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(rs[i-1]) {
			words = append(words, string(cur))
			cur = cur[:0]
		}
		cur = append(cur, r)
	}
	words = append(words, string(cur))
	for i, w := range words {
		allCaps := len([]rune(w)) > 1 && w == strings.ToUpper(w)
		if i > 0 && !allCaps {
			w = strings.ToLower(w)
		}
		if i == 0 {
			r := []rune(w)
			r[0] = unicode.ToUpper(r[0])
			w = string(r)
		}
		words[i] = w
	}
	return strings.Join(words, " ")
}

// ParseKinds reads the kind schemas the server serves: a JSON array of
// {"id","version","schema"}, or an object with that array under "kinds".
func ParseKinds(b []byte) (map[string]*Field, error) {
	var list []struct {
		ID     string          `json:"id"`
		Schema json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		var wrapped struct {
			Kinds json.RawMessage `json:"kinds"`
		}
		if json.Unmarshal(b, &wrapped) != nil || len(wrapped.Kinds) == 0 {
			return nil, fmt.Errorf("kinds: %w", err)
		}
		if err := json.Unmarshal(wrapped.Kinds, &list); err != nil {
			return nil, fmt.Errorf("kinds: %w", err)
		}
	}
	out := make(map[string]*Field, len(list))
	for _, k := range list {
		f, err := ParseSchema(k.Schema)
		if err != nil {
			return nil, fmt.Errorf("kind %s: %w", k.ID, err)
		}
		out[k.ID] = f
	}
	return out, nil
}
