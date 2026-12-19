package form

import (
	"encoding/json"
	"fmt"
	"sort"
)

// MergePatch applies an RFC 7386 merge patch to a config. The inspector uses
// it to show its own queued edits before the server's snapshot has them.
func MergePatch(config, patch json.RawMessage) (json.RawMessage, error) {
	base, err := decode(config)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	p, err := decode(patch)
	if err != nil {
		return nil, fmt.Errorf("patch: %w", err)
	}
	return json.Marshal(merge(base, p))
}

func merge(target, patch any) any {
	pm, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	tm, ok := target.(map[string]any)
	if !ok {
		tm = map[string]any{}
	}
	out := make(map[string]any, len(tm)+len(pm))
	for k, v := range tm {
		out[k] = v
	}
	for k, v := range pm {
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = merge(out[k], v)
	}
	return out
}

// Infer makes a form from a config value alone, for a server that does not
// publish the kind's schema: one control per value present, typed by the
// value. Object properties are sorted by key; an array takes its element
// shape from its first element.
func Infer(config json.RawMessage) *Field {
	v, err := decode(config)
	m, ok := v.(map[string]any)
	if err != nil || !ok {
		return &Field{Kind: Object}
	}
	f := inferValue(m, "", "")
	return f
}

func inferValue(v any, key, path string) *Field {
	f := &Field{Key: key, Path: path, Title: Title(key)}
	switch x := v.(type) {
	case string:
		f.Kind = String
	case bool:
		f.Kind = Boolean
	case json.Number:
		f.Kind = Number
		if _, err := x.Int64(); err == nil {
			f.Kind = Integer
		}
	case []any:
		f.Kind = Array
		f.Items = &Field{Kind: JSON, Path: path + "/*"}
		if len(x) > 0 {
			f.Items = inferValue(x[0], "", path+"/*")
		}
	case map[string]any:
		f.Kind = Object
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			f.Props = append(f.Props, inferValue(x[k], k, Join(path, k)))
		}
	default:
		f.Kind = JSON
	}
	return f
}
