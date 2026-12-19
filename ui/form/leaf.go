package form

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Leaf is an edit of one value in a config: where it is, what the person
// started from (StartOf, taken when they began) and what they set. It is
// turned into a patch only when it is sent, from the latest config.
type Leaf struct {
	Path   string
	Start  string
	Val    json.RawMessage
	Remove bool
}

// StartOf describes what is at path now: the IDs of the list items on the way
// and the value. An edit compares it with the latest config when it is sent.
func StartOf(cfg json.RawMessage, path string) string { return Fingerprint(cfg, path, true) }

// Patch builds the merge patch of the leaf from the latest config. A leaf in an
// array is rebuilt into the whole array from that config, so what was written
// into its siblings meanwhile is kept. When the value at the path is no longer
// the one the person started from (someone else changed it, or the list shifted)
// nothing is built and changed is true, unless apply says to send it anyway.
func (l Leaf) Patch(latest json.RawMessage, apply bool) (patch json.RawMessage, changed bool, err error) {
	if !apply && StartOf(latest, l.Path) != l.Start {
		return nil, true, nil
	}
	_, patch, err = PatchFor(latest, l.Path, l.Val, l.Remove)
	return patch, false, err
}

// NowText is the value at path in cfg as a control shows it, for telling the
// person what it is now.
func NowText(f *Field, cfg json.RawMessage, path string) string {
	raw, ok := Lookup(cfg, path)
	if !ok {
		return "(not set)"
	}
	if t := Text(f, raw); t != "" {
		return t
	}
	return "(empty)"
}

// Anchor rewrites a pointer so that every array position that holds an object
// with a string "id" is named by that ID: "/tables/#t2/columns" instead of
// "/tables/1/columns". Positions without an ID stay numbers. The anchor of a
// list stays valid when items are added, removed or reordered around it.
func Anchor(config json.RawMessage, path string) string {
	cur, err := decode(config)
	if err != nil {
		return path
	}
	out := ""
	for _, t := range Tokens(path) {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[t]
		case []any:
			i, err := strconv.Atoi(t)
			if err != nil || i < 0 || i >= len(c) {
				cur = nil
				break
			}
			cur = c[i]
			if m, ok := cur.(map[string]any); ok {
				if id, has := m["id"].(string); has && id != "" {
					t = "#" + id
				}
			}
		default:
			cur = nil
		}
		out = Join(out, t)
	}
	return out
}

// ResolveAnchor turns an anchor back into a pointer into the current config.
// It reports false when an item the anchor names is gone.
func ResolveAnchor(config json.RawMessage, anchor string) (string, bool) {
	cur, err := decode(config)
	if err != nil {
		return "", false
	}
	out := ""
	for _, t := range Tokens(anchor) {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[t]
		case []any:
			idx := -1
			if id, named := strings.CutPrefix(t, "#"); named {
				for i, el := range c {
					if m, ok := el.(map[string]any); ok && m["id"] == id {
						idx = i
						break
					}
				}
			} else if i, err := strconv.Atoi(t); err == nil && i >= 0 && i < len(c) {
				idx = i
			}
			if idx < 0 {
				return "", false
			}
			cur = c[idx]
			t = strconv.Itoa(idx)
		default:
			cur = nil
		}
		out = Join(out, t)
	}
	return out, true
}

// AddField is one control of an add form, with the text it holds now.
type AddField struct {
	F    *Field
	Path string // relative to the new item; "" for an item that is one value
	Text string
}

// FieldError says which control of an add form holds invalid text.
type FieldError struct {
	Path string
	Err  error
}

func (e *FieldError) Error() string { return e.Err.Error() }

// CollectAdd builds the new item from the skeleton and the text the controls
// hold now. Invalid text is an error for that control; there is no fall back to
// an earlier valid value. An empty required field is left out, for Missing.
func CollectAdd(item *Field, skeleton json.RawMessage, fields []AddField) (json.RawMessage, error) {
	value := skeleton
	for _, f := range fields {
		val, set, err := Coerce(f.F, f.Text)
		if err == ErrRequired {
			err, set = nil, false
		}
		if err != nil {
			return nil, &FieldError{Path: f.Path, Err: err}
		}
		if f.Path == "" {
			value = val
			if !set {
				value = json.RawMessage(`""`)
			}
			continue
		}
		if value, err = SetIn(value, f.Path, val, !set); err != nil {
			return nil, &FieldError{Path: f.Path, Err: err}
		}
	}
	return value, nil
}

// DropPrefix deletes the entries of m whose key starts with prefix.
func DropPrefix[V any](m map[string]V, prefix string) {
	Retain(m, func(k string) bool { return !strings.HasPrefix(k, prefix) })
}
