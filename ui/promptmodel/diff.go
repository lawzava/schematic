package promptmodel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/lawzava/schematic/internal/fieldpath"
)

// DiffLine is one changed leaf of a proposal's field: its readable name and
// "before → after" (or "added …", "removed").
type DiffLine struct {
	Name   string
	Change string
}

// maxValue is the longest value a diff line shows; longer ones are cut.
const maxValue = 80

// Diff lists what the proposal changes in the field: the leaves of the two
// JSON values that differ, at most max lines and then "and N more". Arrays of
// objects that carry an "id" (or else a "name") are matched by it and named
// by their "name", so a renamed column reads
// "tables › customers › columns › full_name › name: "full_name" → "name""
// instead of two copies of the same truncated array.
func (f Field) Diff(max int) []DiffLine {
	if d, ok := f.itemLine(); ok {
		return []DiffLine{d}
	}
	base := strings.TrimSuffix(f.FieldName(), ": config")
	if f.Path == "" && f.Block == "" {
		base = "config"
	}
	before, okB := decodeValue(f.Current)
	after, okA := decodeValue(f.Proposed)
	if !okB || !okA || before == nil || after == nil {
		// Unset, removed or unreadable: the whole field is the change.
		return []DiffLine{{Name: base, Change: f.Change()}}
	}
	var out []DiffLine
	diffValues(nil, before, after, &out)
	if len(out) == 0 {
		return []DiffLine{{Name: base, Change: f.Change()}}
	}
	for i := range out {
		if out[i].Name == "" {
			out[i].Name = base
		} else {
			out[i].Name = base + " › " + out[i].Name
		}
	}
	if max > 0 && len(out) > max {
		more := len(out) - max
		out = append(out[:max:max], DiffLine{Change: fmt.Sprintf("and %d more", more)})
	}
	return out
}

// itemLine reads a field that adds or removes a whole item of an id-keyed
// list (its path ends in an id segment, package fieldpath) as a sentence:
// "store: orders" "add column status (text)", or "store" "remove table
// invoices". It names the item by its name and its type when it has them,
// and the list by its key in the singular; it never shows an id or JSON.
func (f Field) itemLine() (DiffLine, bool) {
	segs, err := fieldpath.Split(f.Path)
	if err != nil || len(segs) < 2 || !segs[len(segs)-1].IsID || segs[len(segs)-2].IsID {
		return DiffLine{}, false
	}
	before, okB := decodeValue(f.Current)
	after, okA := decodeValue(f.Proposed)
	if !okB || !okA {
		return DiffLine{}, false
	}
	verb, item := "", map[string]any(nil)
	switch b, a := asObject(before), asObject(after); {
	case before == nil && a != nil:
		verb, item = "add", a
	case b != nil && after == nil:
		verb, item = "remove", b
	default:
		return DiffLine{}, false
	}
	change := verb + " " + singularKey(segs[len(segs)-2].Key)
	if name, _ := item["name"].(string); name != "" {
		change += " " + name
	}
	if typ, _ := item["type"].(string); typ != "" && verb == "add" {
		change += " (" + typ + ")"
	}
	// The list's owner: the enclosing item by its name (from the server's
	// label), else the block.
	name := f.Block
	if n := len(segs); n >= 3 && segs[n-3].IsID {
		if parts := strings.Split(f.Label, " › "); len(parts) == n && parts[n-3] != segs[n-3].ID {
			if name != "" {
				name += ": "
			}
			name += parts[n-3]
		}
	}
	return DiffLine{Name: name, Change: change}, true
}

func asObject(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// singularKey names one item of a list key: "columns" is "column",
// "indexes" "index", "profileFields" "profile field".
func singularKey(key string) string {
	var b strings.Builder
	for i, r := range key {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte(' ')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	s := b.String()
	switch {
	case strings.HasSuffix(s, "ies") && len(s) > 3:
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "xes"), strings.HasSuffix(s, "ses"), strings.HasSuffix(s, "ches"), strings.HasSuffix(s, "shes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "s") && !strings.HasSuffix(s, "ss"):
		return s[:len(s)-1]
	}
	return s
}

// decodeValue reads a JSON value. Absent is (nil, true); null is (nil, true)
// too, and the caller tells them apart by the raw bytes.
func decodeValue(raw json.RawMessage) (any, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, true
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, false
	}
	return v, true
}

func diffValues(path []string, a, b any, out *[]DiffLine) {
	if reflect.DeepEqual(a, b) {
		return
	}
	name := strings.Join(path, " › ")
	switch av := a.(type) {
	case map[string]any:
		if bv, ok := b.(map[string]any); ok {
			keys := map[string]bool{}
			for k := range av {
				keys[k] = true
			}
			for k := range bv {
				keys[k] = true
			}
			sorted := make([]string, 0, len(keys))
			for k := range keys {
				sorted = append(sorted, k)
			}
			sort.Strings(sorted)
			for _, k := range sorted {
				x, inA := av[k]
				y, inB := bv[k]
				p := append(append([]string(nil), path...), k)
				switch {
				case inA && inB:
					diffValues(p, x, y, out)
				case inB:
					*out = append(*out, DiffLine{strings.Join(p, " › "), "added " + showValue(y)})
				default:
					*out = append(*out, DiffLine{strings.Join(p, " › "), "removed"})
				}
			}
			return
		}
	case []any:
		if bv, ok := b.([]any); ok && diffArrays(path, av, bv, out) {
			return
		}
	}
	sa, sb := showPair(a, b)
	*out = append(*out, DiffLine{name, sa + " → " + sb})
}

// diffArrays compares two arrays item by item: by key when every item of
// both is an object with a unique "id" (or else "name"), by index when they
// have the same length. It reports false when neither applies, and the
// caller shows the whole arrays.
func diffArrays(path []string, a, b []any, out *[]DiffLine) bool {
	for _, field := range []string{"id", "name"} {
		ka, okA := keyed(a, field)
		kb, okB := keyed(b, field)
		if !okA || !okB {
			continue
		}
		seen := map[string]bool{}
		order := func(xs []any) []string {
			keys := make([]string, len(xs))
			for i, x := range xs {
				keys[i] = x.(map[string]any)[field].(string)
			}
			return keys
		}
		for i, k := range order(a) {
			seen[k] = true
			p := append(append([]string(nil), path...), label(a[i], k))
			if y, ok := kb[k]; ok {
				diffValues(p, ka[k], y, out)
			} else {
				*out = append(*out, DiffLine{strings.Join(p, " › "), "removed"})
			}
		}
		for i, k := range order(b) {
			if !seen[k] {
				p := append(append([]string(nil), path...), label(b[i], k))
				*out = append(*out, DiffLine{strings.Join(p, " › "), "added " + showValue(b[i])})
			}
		}
		// A different order of the same items is a change too.
		common := func(xs []string, in map[string]any) []string {
			var o []string
			for _, k := range xs {
				if _, ok := in[k]; ok {
					o = append(o, k)
				}
			}
			return o
		}
		if !reflect.DeepEqual(common(order(a), kb), common(order(b), ka)) {
			*out = append(*out, DiffLine{strings.Join(path, " › "), "order changed"})
		}
		return true
	}
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		diffValues(append(append([]string(nil), path...), fmt.Sprint(i)), a[i], b[i], out)
	}
	return true
}

// keyed indexes the items of xs by a string field that every item has, once.
func keyed(xs []any, field string) (map[string]any, bool) {
	if len(xs) == 0 {
		return map[string]any{}, true
	}
	out := map[string]any{}
	for _, x := range xs {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, false
		}
		k, ok := m[field].(string)
		if !ok || k == "" {
			return nil, false
		}
		if _, dup := out[k]; dup {
			return nil, false
		}
		out[k] = m
	}
	return out, true
}

// label names an array item: its name when it has one, else its key.
func label(item any, key string) string {
	if m, ok := item.(map[string]any); ok {
		if n, ok := m["name"].(string); ok && n != "" {
			return n
		}
	}
	return key
}

// showValue is a value as compact JSON, cut to maxValue characters.
func showValue(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return cut(string(b))
}

func cut(s string) string {
	r := []rune(s)
	if len(r) > maxValue {
		return string(r[:maxValue-1]) + "…"
	}
	return s
}

// showPair shows two values that differ, each within maxValue characters.
// A long value is cut to a window around the first character where the two
// differ, with "…" where text is left out, so two long strings that differ
// late do not look the same.
func showPair(a, b any) (string, string) {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return showValue(a), showValue(b)
	}
	ra, rb := []rune(string(ja)), []rune(string(jb))
	d := 0
	for d < len(ra) && d < len(rb) && ra[d] == rb[d] {
		d++
	}
	return window(ra, d), window(rb, d)
}

// lead is how much text before the first difference a window keeps.
const lead = 20

func window(r []rune, at int) string {
	if len(r) <= maxValue {
		return string(r)
	}
	start := max(at-lead, 0)
	prefix := ""
	if start > 0 {
		prefix = "…"
	}
	room := maxValue - len([]rune(prefix))
	if start > 0 && len(r)-start < room {
		start = len(r) - room // the end is in view: use the room before it
	}
	end := start + room
	if end >= len(r) {
		return prefix + string(r[start:])
	}
	return prefix + string(r[start:end-1]) + "…"
}
