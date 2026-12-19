package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/internal/fieldpath"
)

// The functions in this file are pure: no I/O, no clock.

// decodeJSON decodes one JSON value, keeping numbers exact.
func decodeJSON(raw []byte) (any, error) {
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

// canonicalJSON encodes v with sorted object keys and no insignificant
// whitespace, so equal values give equal bytes.
func canonicalJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(fmt.Sprintf("model: encode canonical JSON: %v", err)) // v only holds decoded JSON
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// parseObject parses raw as a JSON object. Empty input means {}.
func parseObject(raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("want a JSON object")
	}
	return m, nil
}

// mergePatch applies an RFC 7386 JSON merge patch and returns the result.
func mergePatch(target, patch any) any {
	pm, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	tm, ok := target.(map[string]any)
	if !ok {
		tm = map[string]any{}
	}
	for k, v := range pm {
		if v == nil {
			delete(tm, k)
			continue
		}
		tm[k] = mergePatch(tm[k], v)
	}
	return tm
}

// leaf is one field a merge patch writes: the JSON pointer of the field, and
// whether the patch deletes it (null).
type leaf struct {
	Path   string
	Delete bool
}

// patchLeaves lists, in sorted order, the fields a merge patch writes.
// Objects are merged, so only non-object values are leaves; arrays replace
// wholesale and are leaves. An empty object below the root is a leaf too,
// because it replaces a non-object value.
func patchLeaves(patch any) []leaf { return leavesOf(patch, true) }

// configLeaves lists the fields of a complete config. Unlike in a patch, a
// null is a stored value here, not a deletion.
func configLeaves(cfg any) []leaf { return leavesOf(cfg, false) }

func leavesOf(patch any, nullDeletes bool) []leaf {
	var out []leaf
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok || (len(m) == 0 && prefix != "") {
			out = append(out, leaf{Path: prefix, Delete: nullDeletes && v == nil})
			return
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			walk(prefix+"/"+escapePointer(k), m[k])
		}
	}
	walk("", patch)
	return out
}

func escapePointer(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}

func unescapePointer(s string) string {
	s = strings.ReplaceAll(s, "~1", "/")
	return strings.ReplaceAll(s, "~0", "~")
}

// splitPointer splits a JSON pointer into its unescaped segments. The
// pointer must be non-empty and start with "/".
func splitPointer(p string) ([]string, error) {
	if !strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("JSON pointer %q must start with /", p)
	}
	segs := strings.Split(p[1:], "/")
	for i, s := range segs {
		segs[i] = unescapePointer(s)
	}
	return segs, nil
}

// getAt returns the value at provenance path p inside root: object keys, and
// items of id-keyed arrays by id (package fieldpath). Array indexes are not
// followed: provenance never names an item by position.
func getAt(root any, p string) (any, bool) {
	segs, err := fieldpath.Split(p)
	if err != nil {
		return nil, false
	}
	cur := root
	for _, s := range segs {
		if _, isArray := cur.([]any); isArray && !s.IsID {
			return nil, false
		}
		var ok bool
		if cur, ok = fieldpath.Step(cur, s); !ok {
			return nil, false
		}
	}
	return cur, true
}

// setAt sets the value at path p, creating or replacing intermediate object
// values with objects. root must be an object. An id segment selects an item
// of an id-keyed array; when the last segment names an item the array does
// not hold, v is appended (the array is created when missing). An item
// missing in the middle of the path cannot be created and is an error.
func setAt(root map[string]any, p string, v any) error {
	segs, err := fieldpath.Split(p)
	if err != nil {
		return err
	}
	var cur any = root
	for i, s := range segs {
		last := i == len(segs)-1
		if s.IsID {
			arr, _ := cur.([]any)
			idx := -1
			if arr != nil && fieldpath.IDKeyed(arr) {
				idx = fieldpath.Index(arr, s.ID)
			}
			if !last {
				if idx < 0 {
					return fmt.Errorf("%w: %s: the item %q no longer exists", ErrInvalid, p, s.ID)
				}
				cur = arr[idx]
				continue
			}
			if idx >= 0 {
				arr[idx] = v
			} else {
				arr = append(arr, v)
			}
			return setParent(root, segs[:i], arr)
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: %s: no object at %q", ErrInvalid, p, s.Key)
		}
		if last {
			m[s.Key] = v
			return nil
		}
		next := m[s.Key]
		if segs[i+1].IsID {
			if _, isArray := next.([]any); !isArray && next != nil {
				return fmt.Errorf("%w: %s: no list at %q", ErrInvalid, p, s.Key)
			}
		} else if _, isObject := next.(map[string]any); !isObject {
			next = map[string]any{}
			m[s.Key] = next
		}
		cur = next
	}
	return nil
}

// setParent stores arr, an array that may have grown, at the path segs.
func setParent(root map[string]any, segs []fieldpath.Segment, arr []any) error {
	if len(segs) == 0 {
		return fmt.Errorf("%w: the config is not a list", ErrInvalid)
	}
	var parent any = root
	for _, s := range segs[:len(segs)-1] {
		var ok bool
		if parent, ok = fieldpath.Step(parent, s); !ok {
			return fmt.Errorf("%w: path is gone", ErrInvalid)
		}
	}
	s := segs[len(segs)-1]
	switch c := parent.(type) {
	case map[string]any:
		if !s.IsID {
			c[s.Key] = arr
			return nil
		}
	case []any:
		if i := fieldpath.Index(c, s.ID); s.IsID && i >= 0 {
			c[i] = arr
			return nil
		}
	}
	return fmt.Errorf("%w: cannot store a list there", ErrInvalid)
}

// deleteAt removes the value at path p if it exists. An id segment last
// removes that item from its array, keeping the order of the others.
func deleteAt(root map[string]any, p string) error {
	segs, err := fieldpath.Split(p)
	if err != nil {
		return err
	}
	parentPath := p[:strings.LastIndex(p, "/")]
	parent, ok := any(root), true
	if parentPath != "" {
		parent, ok = getAt(root, parentPath)
	}
	if !ok {
		return nil
	}
	s := segs[len(segs)-1]
	switch c := parent.(type) {
	case map[string]any:
		if !s.IsID {
			delete(c, s.Key)
		}
	case []any:
		if !s.IsID || !fieldpath.IDKeyed(c) {
			return nil
		}
		if i := fieldpath.Index(c, s.ID); i >= 0 {
			return setParent(root, segs[:len(segs)-1], slices.Delete(slices.Clone(c), i, i+1))
		}
	}
	return nil
}

// overlaps reports whether two slash-separated paths are equal or one is an
// ancestor of the other. It works for JSON pointers and for touch keys.
func overlaps(a, b string) bool {
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
