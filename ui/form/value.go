package form

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Tokens splits a JSON pointer into its unescaped tokens. "" is the root.
func Tokens(p string) []string {
	if p == "" {
		return nil
	}
	parts := strings.Split(p[1:], "/")
	for i, s := range parts {
		s = strings.ReplaceAll(s, "~1", "/")
		parts[i] = strings.ReplaceAll(s, "~0", "~")
	}
	return parts
}

// Join appends one key to a JSON pointer.
func Join(parent, key string) string {
	key = strings.ReplaceAll(key, "~", "~0")
	return parent + "/" + strings.ReplaceAll(key, "/", "~1")
}

func decode(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// Lookup returns the value at a JSON pointer in a config.
func Lookup(config json.RawMessage, path string) (json.RawMessage, bool) {
	cur, err := decode(config)
	if err != nil {
		return nil, false
	}
	for _, t := range Tokens(path) {
		switch c := cur.(type) {
		case map[string]any:
			v, ok := c[t]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(t)
			if err != nil || i < 0 || i >= len(c) {
				return nil, false
			}
			cur = c[i]
		default:
			return nil, false
		}
	}
	b, err := json.Marshal(cur)
	if err != nil {
		return nil, false
	}
	return b, true
}

// Text is the text a control shows for a stored value: strings unquoted,
// numbers as written, JSON values as compact JSON, missing and null as "".
func Text(f *Field, raw json.RawMessage) string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return ""
	}
	if f.Kind != JSON {
		var s string
		if json.Unmarshal(t, &s) == nil {
			return s
		}
	}
	return string(t)
}

// ErrRequired is returned for an empty value of a required field.
var ErrRequired = errors.New("This field is required.")

// Coerce turns control text into the JSON value for a field. set is false
// with no error when the text is empty and the field is optional: the caller
// removes the field.
func Coerce(f *Field, text string) (val json.RawMessage, set bool, err error) {
	switch f.Kind {
	case String:
		if text == "" {
			if f.Required {
				return nil, false, ErrRequired
			}
			return nil, false, nil
		}
		if n := len([]rune(text)); n < f.MinLen {
			return nil, false, fmt.Errorf("Use at least %d characters.", f.MinLen)
		}
		b, _ := json.Marshal(text)
		return b, true, nil
	case Integer, Number:
		t := strings.TrimSpace(text)
		if t == "" {
			if f.Required {
				return nil, false, ErrRequired
			}
			return nil, false, nil
		}
		n, perr := strconv.ParseFloat(t, 64)
		if perr != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false, errors.New("Enter a number.")
		}
		var text string
		if f.Kind == Integer {
			// Integers are parsed as integers: a float64 cannot hold every int64.
			i, ierr := strconv.ParseInt(t, 10, 64)
			if ierr != nil {
				return nil, false, errors.New("Enter a whole number.")
			}
			n, text = float64(i), strconv.FormatInt(i, 10)
		} else if json.Valid([]byte(t)) {
			text = t // as typed: "1.10" stays "1.10"
		} else {
			text = strconv.FormatFloat(n, 'f', -1, 64)
		}
		if f.Min != nil && n < *f.Min {
			return nil, false, fmt.Errorf("Use %s or more.", trimFloat(*f.Min))
		}
		if f.Max != nil && n > *f.Max {
			return nil, false, fmt.Errorf("Use %s or less.", trimFloat(*f.Max))
		}
		return json.RawMessage(text), true, nil
	case Enum:
		if text == "" {
			if f.Required {
				return nil, false, ErrRequired
			}
			return nil, false, nil
		}
		for _, o := range f.Options {
			if o == text {
				b, _ := json.Marshal(text)
				return b, true, nil
			}
		}
		return nil, false, errors.New("Choose one of the listed values.")
	case Boolean:
		return json.RawMessage(strconv.FormatBool(text == "true")), true, nil
	default: // JSON
		t := strings.TrimSpace(text)
		if t == "" {
			if f.Required {
				return nil, false, ErrRequired
			}
			return nil, false, nil
		}
		// Decode with UseNumber so digits are kept exactly as written.
		v, err := decode(json.RawMessage(t))
		if err != nil || !json.Valid([]byte(t)) {
			return nil, false, errors.New("This is not valid JSON.")
		}
		if hasMergeNull(v) {
			return nil, false, errors.New("A merge patch cannot store null inside this value. Leave the key out instead.")
		}
		b, _ := json.Marshal(v)
		return b, true, nil
	}
}

func trimFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// PatchFor builds the RFC 7386 merge patch that sets (or, with remove, deletes)
// the value at path. A merge patch replaces arrays whole, so a path that goes
// through an array patches that whole array: the returned patchPath is then the
// array's pointer, which is also the granularity of its field source and of a
// conflict.
func PatchFor(config json.RawMessage, path string, value json.RawMessage, remove bool) (patchPath string, patch json.RawMessage, err error) {
	root, err := decode(config)
	if err != nil {
		return "", nil, fmt.Errorf("config: %w", err)
	}
	var v any
	if !remove {
		if v, err = decode(value); err != nil {
			return "", nil, fmt.Errorf("value: %w", err)
		}
	}
	toks := Tokens(path)
	if len(toks) == 0 {
		return "", nil, errors.New("path is empty")
	}
	// Walk to the first array on the path.
	cur := root
	for i, t := range toks {
		switch c := cur.(type) {
		case map[string]any:
			next, ok := c[t]
			if !ok {
				return nest(toks, v, remove)
			}
			cur = next
			if _, isArr := next.([]any); isArr && i+1 < len(toks) {
				arr, err := setIn(next, toks[i+1:], v, remove)
				if err != nil {
					return "", nil, err
				}
				return nest(toks[:i+1], arr, false)
			}
		case nil:
			return nest(toks, v, remove)
		default:
			return "", nil, fmt.Errorf("%s is not an object", pointerOf(toks[:i]))
		}
	}
	// The value replaces the old one: a merge patch would merge two objects, so
	// the keys that disappeared are named with an explicit null.
	if !remove {
		v = replaceNulls(cur, v)
	}
	return nest(toks, v, remove)
}

// replaceNulls turns the object nw into a merge patch that makes old equal nw:
// keys of old that nw lacks become null, recursively.
func replaceNulls(old, nw any) any {
	om, ok := old.(map[string]any)
	nm, ok2 := nw.(map[string]any)
	if !ok || !ok2 {
		return nw
	}
	out := make(map[string]any, len(om)+len(nm))
	for k, v := range nm {
		if ov, has := om[k]; has {
			v = replaceNulls(ov, v)
		}
		out[k] = v
	}
	for k := range om {
		if _, has := nm[k]; !has {
			out[k] = nil
		}
	}
	return out
}

// hasMergeNull reports whether v holds a null that a merge patch would read as
// a deletion: a null value, or a null member of an object. Arrays are replaced
// whole, so a null element is stored as it is.
func hasMergeNull(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case map[string]any:
		for _, c := range x {
			if hasMergeNull(c) {
				return true
			}
		}
	}
	return false
}

// SetIn returns raw with the value at the relative pointer path set, or
// removed. It edits a value that is not in the config yet, such as a draft.
func SetIn(raw json.RawMessage, path string, value json.RawMessage, remove bool) (json.RawMessage, error) {
	root, err := decode(raw)
	if err != nil {
		return nil, err
	}
	var v any
	if !remove {
		if v, err = decode(value); err != nil {
			return nil, err
		}
	}
	toks := Tokens(path)
	if len(toks) == 0 {
		return nil, errors.New("path is empty")
	}
	out, err := setIn(root, toks, v, remove)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// Missing lists the required fields, as pointers relative to raw, that raw
// lacks or holds as an empty string, looking into nested objects and arrays.
// An empty string value that is itself a required text is reported as "".
func Missing(f *Field, raw json.RawMessage) []string {
	v, err := decode(raw)
	if err != nil {
		return []string{""}
	}
	var out []string
	var walk func(f *Field, v any, path string)
	walk = func(f *Field, v any, path string) {
		switch f.Kind {
		case Object:
			m, _ := v.(map[string]any)
			for _, p := range f.Props {
				c, has := m[p.Key]
				if has && !isEmptyText(p, c) {
					walk(p, c, Join(path, p.Key))
				} else if p.Required {
					out = append(out, Join(path, p.Key))
				}
			}
		case Array:
			list, _ := v.([]any)
			for i, el := range list {
				walk(f.Items, el, Join(path, strconv.Itoa(i)))
			}
		case String, Enum:
			if isEmptyText(f, v) {
				out = append(out, path)
			}
		}
	}
	walk(f, v, "")
	return out
}

func isEmptyText(f *Field, v any) bool {
	s, ok := v.(string)
	return ok && s == "" && (f.Kind == String || f.Kind == Enum)
}

// Leaves lists the fields a merge patch writes, as the server counts them for
// conflicts: non-object values (arrays included), empty objects and nulls.
func Leaves(patch json.RawMessage) []string {
	v, err := decode(patch)
	if err != nil {
		return nil
	}
	var out []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok || (len(m) == 0 && prefix != "") {
			out = append(out, prefix)
			return
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			walk(Join(prefix, k), m[k])
		}
	}
	walk("", v)
	return out
}

func pointerOf(toks []string) string {
	ptr := ""
	for _, t := range toks {
		ptr = Join(ptr, t)
	}
	return ptr
}

// nest wraps leaf in objects for toks and returns the pointer of toks.
func nest(toks []string, leaf any, remove bool) (string, json.RawMessage, error) {
	if remove {
		leaf = nil
	}
	ptr := pointerOf(toks)
	cur := leaf
	for i := len(toks) - 1; i >= 0; i-- {
		cur = map[string]any{toks[i]: cur}
	}
	b, err := json.Marshal(cur)
	return ptr, b, err
}

// setIn returns a copy of cur with the value at toks set or removed.
func setIn(cur any, toks []string, v any, remove bool) (any, error) {
	if len(toks) == 0 {
		return v, nil
	}
	switch c := cur.(type) {
	case map[string]any:
		out := make(map[string]any, len(c)+1)
		for k, x := range c {
			out[k] = x
		}
		if len(toks) == 1 && remove {
			delete(out, toks[0])
			return out, nil
		}
		next, err := setIn(c[toks[0]], toks[1:], v, remove)
		if err != nil {
			return nil, err
		}
		out[toks[0]] = next
		return out, nil
	case []any:
		i, err := strconv.Atoi(toks[0])
		if err != nil || i < 0 || i >= len(c) {
			return nil, fmt.Errorf("index %q is not in the list", toks[0])
		}
		if len(toks) == 1 && remove {
			return append(append([]any{}, c[:i]...), c[i+1:]...), nil
		}
		out := append([]any{}, c...)
		next, err := setIn(c[i], toks[1:], v, remove)
		if err != nil {
			return nil, err
		}
		out[i] = next
		return out, nil
	case nil:
		// A path through something that does not exist yet creates objects.
		return setIn(map[string]any{}, toks, v, remove)
	}
	return nil, fmt.Errorf("%q is not inside an object or list", toks[0])
}

// ArrayAppend builds the patch that appends item to the array at path,
// creating the array when it is absent.
func ArrayAppend(config json.RawMessage, path string, item json.RawMessage) (string, json.RawMessage, error) {
	it, err := decode(item)
	if err != nil {
		return "", nil, fmt.Errorf("item: %w", err)
	}
	list, err := arrayAt(config, path)
	if err != nil {
		return "", nil, err
	}
	b, _ := json.Marshal(append(list, it))
	return PatchFor(config, path, b, false)
}

// ArrayRemove builds the patch that removes element i of the array at path.
func ArrayRemove(config json.RawMessage, path string, i int) (string, json.RawMessage, error) {
	list, err := arrayAt(config, path)
	if err != nil {
		return "", nil, err
	}
	if i < 0 || i >= len(list) {
		return "", nil, fmt.Errorf("item %d is not in the list", i)
	}
	b, _ := json.Marshal(append(append([]any{}, list[:i]...), list[i+1:]...))
	return PatchFor(config, path, b, false)
}

func arrayAt(config json.RawMessage, path string) ([]any, error) {
	raw, ok := Lookup(config, path)
	if !ok {
		return []any{}, nil
	}
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok {
		if v == nil {
			return []any{}, nil
		}
		return nil, fmt.Errorf("%s is not a list", path)
	}
	return list, nil
}

// Skeleton is the starting value of a new array element. A string property
// named "id" is filled in with a generated stable ID, and a boolean
// "nullable" starts true; the person types the rest, and the server checks
// it. A new column is nullable because a required column without a default
// rebuilds the table, and cannot be added to a table with rows (issue #102).
// The kind schema keeps its default false: this applies to the add form only.
func Skeleton(item *Field, newID func(prefix string) string) json.RawMessage {
	switch item.Kind {
	case Object:
		obj := map[string]any{}
		for _, p := range item.Props {
			switch {
			case p.Key == "id" && p.Kind == String:
				obj["id"] = newID("i")
			case p.Key == "nullable" && p.Kind == Boolean:
				obj["nullable"] = true
			}
		}
		b, _ := json.Marshal(obj)
		return b
	case String, Enum:
		return json.RawMessage(`""`)
	case Integer, Number:
		return json.RawMessage(`0`)
	case Boolean:
		return json.RawMessage(`false`)
	case Array:
		return json.RawMessage(`[]`)
	}
	return json.RawMessage(`null`)
}
