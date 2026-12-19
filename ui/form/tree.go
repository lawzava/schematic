package form

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/lawzava/schematic/internal/fieldpath"
)

// NodeType is what a Node draws as.
type NodeType int

const (
	// NGroup is an object: its Children are its properties. The root group has
	// no label.
	NGroup NodeType = iota
	// NScalar is one control.
	NScalar
	// NList is an array: Children are Items, and AddLabel is the add button.
	NList
	// NItem is one array element: a collapsible card with a remove button.
	NItem
	// NMap is an object with free keys: Children are Scalars, one per entry,
	// labelled with the entry's key.
	NMap
)

// Node is one element of the generated form for a config value. Build makes
// the tree from a schema and a value; the DOM code only draws it.
type Node struct {
	Type NodeType
	// Key names the control in the inspector ("config:/tables/0/name"). It is
	// also what a problem is shown against.
	Key   string
	Path  string // JSON pointer into the config
	Label string
	Field *Field // the schema node; for an NItem, the element schema

	// NScalar: Value is the text to show, Placeholder the default, Checked the
	// state of a Boolean.
	Value       string
	Placeholder string
	Checked     bool

	// ShowSource says that the node carries a source chip. Source is empty
	// when the server does not report sources. Pinned means a person or an
	// agent chose the value, so it can be reset; ResetPath is the path of the
	// source row to reset.
	ShowSource bool
	Source     string
	Pinned     bool
	ResetPath  string
	// Rationale is the reason an LLM change gave for the value, shown next to
	// the chip.
	Rationale string

	// Inherited marks a source chip taken from an ancestor's row: a field inside
	// a list item without ids has no row of its own, the list does.
	Inherited bool
	// ChipOnly marks a field inside a list item: its chip has no reset and no
	// rationale line. In a list whose items carry ids the chip is the field's
	// own (provenance is per item field, M3); otherwise it is inherited.
	ChipOnly bool

	// Sub is the inline form that adds an item to this list (NList). It is a
	// tree of its own, outside the config: nothing in it is stored until Save.
	// Form names the list a node of such a form belongs to; Inline marks them,
	// so that nothing can be added to it.
	Sub    *Node
	Form   string
	Inline bool

	Index    int    // NItem: position in its list
	Summary  string // NItem: what to show next to its number
	AddLabel string // NList and Map: the add button
	Children []*Node
}

// SourceFunc looks up the source row that decides the value at a path. ok is
// false when sources are not known.
type SourceFunc func(path string) (SourceRow, bool)

// Build turns a schema and a config into the form tree. override, when not
// nil, gives the text a person has typed into a control and not committed.
func Build(root *Field, config json.RawMessage, src SourceFunc, override func(key string) (string, bool)) *Node {
	return BuildWith(root, config, Options{Source: src, Override: override})
}

// Options are the inputs of BuildWith.
type Options struct {
	Source   SourceFunc
	Override func(key string) (string, bool)
	// KeyPrefix replaces "config:" in control keys. The inline add form uses its
	// own, so no key of it can equal a key of the config, whatever the config's
	// own keys look like.
	KeyPrefix string
}

// BuildWith is Build with options.
func BuildWith(root *Field, config json.RawMessage, o Options) *Node {
	b := builder{config: config, src: o.Source, override: o.Override, prefix: o.KeyPrefix}
	n := b.node(root, "", "", false)
	if n.Type != NGroup {
		return &Node{Type: NGroup, Children: []*Node{n}}
	}
	n.Label = ""
	return n
}

type builder struct {
	config   json.RawMessage
	src      SourceFunc
	override func(string) (string, bool)
	prefix   string
}

func (b *builder) key(path string) string {
	if b.prefix != "" {
		return b.prefix + path
	}
	return "config:" + path
}

func (b *builder) itemKey(path string) string {
	if b.prefix != "" {
		return b.prefix + "item:" + path
	}
	return "item:" + path
}

// source sets the chip of n from the row for sp, the provenance path of n:
// its JSON pointer with items of id-keyed lists named by id (package
// fieldpath). Inside a list item the chip cannot be reset on its own, and it
// is inherited unless the field has a row of its own.
func (b *builder) source(n *Node, sp string, inList bool) {
	if b.src == nil {
		return
	}
	n.ShowSource = true
	n.ChipOnly = inList
	row, ok := b.src(sp)
	if !ok {
		n.Inherited = inList
		return
	}
	n.Source = row.Source
	n.Rationale = row.Rationale
	if inList {
		n.Inherited = row.Path != sp && !row.Derived
		return
	}
	if Pinned(row.Source) && !row.Derived {
		n.Pinned, n.ResetPath = true, row.Path
	}
}

// node builds the control for the value at path; sp is its provenance path
// (see source).
func (b *builder) node(f *Field, path, sp string, inList bool) *Node {
	label := f.Title
	switch f.Kind {
	case Object:
		n := &Node{Type: NGroup, Key: b.key(path), Path: path, Label: label, Field: f}
		for _, p := range f.Props {
			if p.Internal {
				continue
			}
			n.Children = append(n.Children, b.node(p, Join(path, p.Key), Join(sp, p.Key), inList))
		}
		return n
	case Array:
		n := &Node{Type: NList, Key: b.key(path), Path: path, Label: label, Field: f, AddLabel: "Add " + singular(label, f.Items)}
		b.source(n, sp, inList)
		raw, _ := Lookup(b.config, path)
		var items []any
		_ = json.Unmarshal(raw, &items)
		keyed := fieldpath.IDKeyed(items)
		for i, it := range items {
			isp := Join(sp, strconv.Itoa(i))
			if id, _ := fieldpath.ItemID(it); keyed {
				isp = fieldpath.Item(sp, id)
			}
			n.Children = append(n.Children, b.item(f.Items, Join(path, strconv.Itoa(i)), isp, i, label))
		}
		return n
	case Map:
		n := &Node{Type: NMap, Key: b.key(path), Path: path, Label: label, Field: f, AddLabel: "Add entry"}
		raw, _ := Lookup(b.config, path)
		var entries map[string]json.RawMessage
		_ = json.Unmarshal(raw, &entries)
		keys := make([]string, 0, len(entries))
		for k := range entries {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c := b.scalar(f.Items, Join(path, k), inList)
			c.Label = k
			b.source(c, Join(sp, k), inList)
			n.Children = append(n.Children, c)
		}
		return n
	}
	n := b.scalar(f, path, inList)
	b.source(n, sp, inList)
	return n
}

func (b *builder) item(f *Field, path, sp string, i int, listLabel string) *Node {
	n := &Node{Type: NItem, Key: b.itemKey(path), Path: path, Index: i, Field: f,
		Label: capitalizeFirst(singular(listLabel, f)) + " " + strconv.Itoa(i+1)}
	if f.Kind == Object {
		for _, key := range []string{"name", "slug", "title", "id"} {
			if v, ok := Lookup(b.config, Join(path, key)); ok {
				var s string
				if json.Unmarshal(v, &s) == nil && s != "" {
					n.Summary = s
					break
				}
			}
		}
		for _, p := range f.Props {
			if p.Internal {
				continue
			}
			n.Children = append(n.Children, b.node(p, Join(path, p.Key), Join(sp, p.Key), true))
		}
		return n
	}
	c := b.node(f, path, sp, true)
	if c.Type == NScalar {
		c.Label = n.Label
		n.Summary = c.Value
	}
	n.Children = []*Node{c}
	return n
}

func (b *builder) scalar(f *Field, path string, inList bool) *Node {
	n := &Node{Type: NScalar, Key: b.key(path), Path: path, Label: f.Title, Field: f}
	raw, present := Lookup(b.config, path)
	def := Text(f, f.Default)
	if present {
		n.Value = Text(f, raw)
		n.Checked = string(raw) == "true"
	} else {
		n.Checked = string(f.Default) == "true"
		n.Placeholder = def
	}
	if b.override != nil {
		if v, ok := b.override(n.Key); ok {
			n.Value = v
			if f.Kind == Boolean {
				n.Checked = v == "true"
			}
		}
	}
	return n
}

// Signature describes the shape of the form: which controls exist, in which
// order, with which labels and options. It leaves out values, sources and
// problems, so a change that only edits a value can update the controls in
// place instead of rebuilding them (and losing the focus of the one being
// typed in).
func (n *Node) Signature() string {
	var sb strings.Builder
	n.signature(&sb)
	return sb.String()
}

func (n *Node) signature(sb *strings.Builder) {
	sb.WriteByte('(')
	sb.WriteString(strconv.Itoa(int(n.Type)))
	sb.WriteByte(' ')
	sb.WriteString(n.Key)
	sb.WriteByte(' ')
	sb.WriteString(n.Label)
	if n.Field != nil {
		sb.WriteByte(' ')
		sb.WriteString(strconv.Itoa(int(n.Field.Kind)))
		sb.WriteString(strings.Join(n.Field.Options, ","))
	}
	if n.ShowSource {
		sb.WriteString(" s")
	}
	if n.Inherited {
		sb.WriteString(" i")
	}
	if n.ChipOnly {
		sb.WriteString(" c")
	}
	if n.Inline {
		sb.WriteString(" l")
	}
	if n.Sub != nil {
		sb.WriteString(" +")
		n.Sub.signature(sb)
	}
	for _, c := range n.Children {
		c.signature(sb)
	}
	sb.WriteByte(')')
}

// Walk calls fn for n and every node below it.
func (n *Node) Walk(fn func(*Node)) {
	fn(n)
	for _, c := range n.Children {
		c.Walk(fn)
	}
	if n.Sub != nil {
		n.Sub.Walk(fn)
	}
}

func singular(label string, item *Field) string {
	l := strings.ToLower(label)
	switch {
	case strings.HasSuffix(l, "ies") && len(l) > 3:
		l = l[:len(l)-3] + "y"
	case strings.HasSuffix(l, "xes") || strings.HasSuffix(l, "ses"):
		l = l[:len(l)-2]
	case strings.HasSuffix(l, "s") && !strings.HasSuffix(l, "ss") && len(l) > 1:
		l = l[:len(l)-1]
	}
	if l == "" {
		return "item"
	}
	return l
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] -= 'a' - 'A'
	}
	return string(r)
}
