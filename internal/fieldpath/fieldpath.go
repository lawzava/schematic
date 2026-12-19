// Package fieldpath reads the paths of field provenance (design section 5).
// A path is a JSON pointer whose segments may also name an array item by its
// stable id: "/tables/~[t-orders]/columns/~[c-name]/name".
//
// The id segment is "~[" + the id escaped as a JSON pointer token + "]". A
// JSON pointer escapes "~" in a key as "~0", so no key or index segment
// starts with "~[": the two never collide, whatever the keys look like.
//
// An id-keyed array is an array whose every item is an object with a
// non-empty string "id", unique within the array. The kinds give data
// tables, columns and indexes, and the users block's roles and profile
// fields such ids (kinds.withStableIDs); the rule here is structural, so it
// needs no kind.
//
// The package is pure: no I/O.
package fieldpath

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Segment is one step of a path: an object key, an array index, or an
// array item named by its id.
type Segment struct {
	Key  string // the unescaped key or index text, when ID is false
	ID   string // the item's id, when IsID is true
	IsID bool
}

// Escape escapes a key as a JSON pointer token.
func Escape(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}

// Unescape reverses Escape.
func Unescape(s string) string {
	s = strings.ReplaceAll(s, "~1", "/")
	return strings.ReplaceAll(s, "~0", "~")
}

// IDSegment is the raw path segment that names the array item with id.
func IDSegment(id string) string { return "~[" + Escape(id) + "]" }

// Item appends the id segment of an item to an array's path.
func Item(arrayPath, id string) string { return arrayPath + "/" + IDSegment(id) }

// Key appends an object key to a path.
func Key(parent, key string) string { return parent + "/" + Escape(key) }

// parseSegment reads one raw segment.
func parseSegment(raw string) Segment {
	if strings.HasPrefix(raw, "~[") && strings.HasSuffix(raw, "]") && len(raw) > 3 {
		return Segment{ID: Unescape(raw[2 : len(raw)-1]), IsID: true}
	}
	return Segment{Key: Unescape(raw)}
}

// Split splits a non-empty path that starts with "/" into its segments.
func Split(p string) ([]Segment, error) {
	if !strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("JSON pointer %q must start with /", p)
	}
	raw := strings.Split(p[1:], "/")
	out := make([]Segment, len(raw))
	for i, s := range raw {
		out[i] = parseSegment(s)
	}
	return out, nil
}

// HasID reports whether a path names an array item by id.
func HasID(p string) bool { return strings.Contains(p, "/~[") }

// Label is the readable form of a path: segments joined by sep, an id
// segment shown as its id.
func Label(p, sep string) string {
	segs, err := Split(p)
	if err != nil {
		return p
	}
	parts := make([]string, len(segs))
	for i, s := range segs {
		if s.IsID {
			parts[i] = s.ID
		} else {
			parts[i] = s.Key
		}
	}
	return strings.Join(parts, sep)
}

// Readable is Label with an id segment shown as the item's name, read from
// the first of roots (decoded JSON values) that holds the item; an item
// without a name, or in none of them, shows its id.
func Readable(p, sep string, roots ...any) string {
	segs, err := Split(p)
	if err != nil {
		return p
	}
	cur := append([]any(nil), roots...)
	parts := make([]string, len(segs))
	for i, s := range segs {
		parts[i] = s.Key
		if s.IsID {
			parts[i] = s.ID
			for _, c := range cur {
				if item, ok := Step(c, s); ok {
					if m, _ := item.(map[string]any); m != nil {
						if name, _ := m["name"].(string); name != "" {
							parts[i] = name
						}
					}
					break
				}
			}
		}
		for j := range cur {
			cur[j], _ = Step(cur[j], s)
		}
	}
	return strings.Join(parts, sep)
}

// ItemID returns the id of an array item, when it has one.
func ItemID(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	id, ok := m["id"].(string)
	return id, ok && id != ""
}

// IDKeyed reports whether v is an id-keyed array. An empty array is one.
func IDKeyed(v any) bool {
	a, ok := v.([]any)
	if !ok {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, it := range a {
		id, ok := ItemID(it)
		if !ok || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// Index returns the position of the item with id in an id-keyed array, or -1.
func Index(a []any, id string) int {
	for i, it := range a {
		if got, ok := ItemID(it); ok && got == id {
			return i
		}
	}
	return -1
}

// Step reads one segment of cur: a key of an object, an index of an array,
// or the item with an id of an id-keyed array.
func Step(cur any, s Segment) (any, bool) {
	switch c := cur.(type) {
	case map[string]any:
		if s.IsID {
			return nil, false
		}
		v, ok := c[s.Key]
		return v, ok
	case []any:
		if s.IsID {
			if !IDKeyed(c) {
				return nil, false
			}
			i := Index(c, s.ID)
			if i < 0 {
				return nil, false
			}
			return c[i], true
		}
		i, err := strconv.Atoi(s.Key)
		if err != nil || i < 0 || i >= len(c) || strconv.Itoa(i) != s.Key {
			return nil, false
		}
		return c[i], true
	}
	return nil, false
}

// Leaf is one field a write changes: its path, and whether the write removes
// it.
type Leaf struct {
	Path   string
	Delete bool
}

// Pair reports whether writing nw over old (present when oldOK) is compared
// item by item: nw is id-keyed, old is id-keyed or absent, and one of them
// has an item. A present null is a value of its own, not an absent list: the
// write replaces it whole, so a reset can bring the null back.
func Pair(old any, oldOK bool, nw []any) bool {
	if !IDKeyed(nw) {
		return false
	}
	if !oldOK {
		return len(nw) > 0
	}
	oa, ok := old.([]any)
	return ok && IDKeyed(oa) && (len(nw) > 0 || len(oa) > 0)
}

// Diff lists, sorted by path, the leaves below path that change from old
// (present when oldOK) to nw (present when newOK), both decoded the same
// way. Objects are compared key by key. Id-keyed arrays (see Pair) are
// compared item by item: a changed leaf of a kept item, every leaf of an
// added item, one deleting leaf for a removed item; their order is not
// compared. Any other value that differs is one leaf.
func Diff(path string, old any, oldOK bool, nw any, newOK bool) []Leaf {
	if !newOK {
		if !oldOK {
			return nil
		}
		return []Leaf{{Path: path, Delete: true}}
	}
	if oldOK && reflect.DeepEqual(old, nw) {
		return nil
	}
	switch n := nw.(type) {
	case map[string]any:
		o, isObject := old.(map[string]any)
		if oldOK && old != nil && !isObject {
			return []Leaf{{Path: path}} // a value of another type is replaced whole
		}
		if !isObject && len(n) == 0 {
			return []Leaf{{Path: path}}
		}
		keys := make([]string, 0, len(n)+len(o))
		for k := range n {
			keys = append(keys, k)
		}
		for k := range o {
			if _, both := n[k]; !both {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var out []Leaf
		for _, k := range keys {
			ov, ook := o[k]
			nv, nok := n[k]
			out = append(out, Diff(Key(path, k), ov, ook, nv, nok)...)
		}
		return out
	case []any:
		if !Pair(old, oldOK, n) {
			return []Leaf{{Path: path}}
		}
		oa, _ := old.([]any)
		var ids []string
		for _, it := range n {
			id, _ := ItemID(it)
			ids = append(ids, id)
		}
		for _, it := range oa {
			if id, _ := ItemID(it); Index(n, id) < 0 {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		var out []Leaf
		for _, id := range ids {
			oi, ni := Index(oa, id), Index(n, id)
			var ov, nv any
			if oi >= 0 {
				ov = oa[oi]
			}
			if ni >= 0 {
				nv = n[ni]
			}
			out = append(out, Diff(Item(path, id), ov, oi >= 0, nv, ni >= 0)...)
		}
		return out
	}
	return []Leaf{{Path: path}}
}

// Get returns the value at path p inside root, a decoded JSON value. The
// empty path is the root.
func Get(root any, p string) (any, bool) {
	if p == "" {
		return root, true
	}
	segs, err := Split(p)
	if err != nil {
		return nil, false
	}
	cur := root
	for _, s := range segs {
		var ok bool
		if cur, ok = Step(cur, s); !ok {
			return nil, false
		}
	}
	return cur, true
}
