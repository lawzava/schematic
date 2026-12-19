package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The functions in this file map JSON values to YAML nodes and back, exactly:
// object keys sorted, numbers kept as their JSON text, and strings that YAML
// could read as another type quoted.

// decodeJSON decodes one JSON value, keeping numbers exact.
func decodeJSON(raw []byte) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("trailing data after JSON value")
	}
	return v, nil
}

// encodeJSON encodes a decoded value with sorted keys, the store's canonical
// form.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func scalar(tag, value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}

// str is a string scalar. A multi-line string is a literal block when YAML
// can hold it exactly; text with characters a block would change is double
// quoted.
func str(s string) *yaml.Node {
	n := scalar("!!str", s)
	switch {
	case needsQuotes(s), s == "<<": // plain << would read as a merge key
		n.Style = yaml.DoubleQuotedStyle
	case strings.Contains(s, "\n"):
		n.Style = yaml.LiteralStyle
	}
	return n
}

// needsQuotes reports characters that YAML treats as line breaks or
// unprintable, which only a double-quoted scalar keeps exactly.
func needsQuotes(s string) bool {
	for _, r := range s {
		switch {
		case r == '\n':
		case r < 0x20, r == 0x7f, r == 0x85, r == 0x2028, r == 0x2029, r == 0xfeff:
			return true
		}
	}
	return false
}

func intNode(v int64) *yaml.Node { return scalar("!!int", strconv.FormatInt(v, 10)) }

func floatNode(v float64) *yaml.Node {
	s := strconv.FormatFloat(v, 'g', -1, 64)
	return &yaml.Node{Kind: yaml.ScalarNode, Value: s} // plain: YAML reads it as a number
}

func boolNode(v bool) *yaml.Node { return scalar("!!bool", strconv.FormatBool(v)) }

func mapping(pairs ...*yaml.Node) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: pairs}
	if len(pairs) == 0 {
		n.Style = yaml.FlowStyle
	}
	return n
}

func sequence(items ...*yaml.Node) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items}
	if len(items) == 0 {
		n.Style = yaml.FlowStyle
	}
	return n
}

// toYAML converts a decoded JSON value.
func toYAML(v any) (*yaml.Node, error) {
	switch x := v.(type) {
	case nil:
		return scalar("!!null", "null"), nil
	case bool:
		return boolNode(x), nil
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: x.String()}, nil
	case string:
		return str(x), nil
	case []any:
		items := make([]*yaml.Node, 0, len(x))
		for _, e := range x {
			n, err := toYAML(e)
			if err != nil {
				return nil, err
			}
			items = append(items, n)
		}
		return sequence(items...), nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		pairs := make([]*yaml.Node, 0, 2*len(keys))
		for _, k := range keys {
			n, err := toYAML(x[k])
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, str(k), n)
		}
		return mapping(pairs...), nil
	}
	return nil, fmt.Errorf("unexpected JSON value %T", v)
}

var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// fromYAML converts a node back to the JSON value toYAML started from.
func fromYAML(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
			return n.Value, nil
		case "!!bool":
			switch n.Value {
			case "true":
				return true, nil
			case "false":
				return false, nil
			}
		case "!!null":
			return nil, nil
		case "!!int", "!!float":
			if jsonNumber.MatchString(n.Value) {
				return json.Number(n.Value), nil
			}
		}
		return nil, fmt.Errorf("line %d: %q is not a JSON value", n.Line, n.Value)
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := fromYAML(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		err := eachPair(n, func(k string, v *yaml.Node) error {
			val, err := fromYAML(v)
			out[k] = val
			return err
		})
		return out, err
	}
	return nil, fmt.Errorf("line %d: aliases and other YAML features are not part of a snapshot", n.Line)
}

// eachPair walks a mapping's string keys in order and rejects duplicates.
func eachPair(n *yaml.Node, fn func(key string, value *yaml.Node) error) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: want a mapping", n.Line)
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return fmt.Errorf("line %d: a key must be a string", k.Line)
		}
		if seen[k.Value] {
			return fmt.Errorf("line %d: duplicate key %q", k.Line, k.Value)
		}
		seen[k.Value] = true
		if err := fn(k.Value, n.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// encodeYAML writes one document with two-space indentation.
func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeYAML reads one document and returns its top node.
func decodeYAML(b []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, fmt.Errorf("want one YAML document")
	}
	return doc.Content[0], nil
}

// text, integer and number read the scalars of the snapshot's own fields.
func text(n *yaml.Node) (string, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", fmt.Errorf("line %d: want a string", n.Line)
	}
	return n.Value, nil
}

func integer(n *yaml.Node) (int64, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		return 0, fmt.Errorf("line %d: want an integer", n.Line)
	}
	return strconv.ParseInt(n.Value, 10, 64)
}

func number(n *yaml.Node) (float64, error) {
	if n.Kind != yaml.ScalarNode || (n.Tag != "!!int" && n.Tag != "!!float") {
		return 0, fmt.Errorf("line %d: want a number", n.Line)
	}
	return strconv.ParseFloat(n.Value, 64)
}

func boolean(n *yaml.Node) (bool, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!bool" {
		return false, fmt.Errorf("line %d: want true or false", n.Line)
	}
	return strconv.ParseBool(n.Value)
}
