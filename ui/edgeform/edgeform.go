// Package edgeform is the pure part of the edge inspector and of the Link
// tool's connect step (issue #112): the edge config schemas the server
// exports, the controls they ask for, the person's draft of an edge config,
// the merge patch that saves it, and the plain sentence that says what an
// edge grants. It does no I/O and no DOM work.
//
// Edges are the permission model (block-catalog-and-model.md section 4): an
// omitted data-api field keeps its compiled default (all tables, mode read),
// and this package never fills one in on its own. Only NewDraft, the Link
// tool's starting point, proposes an explicit grant that the person sees and
// confirms before it is sent.
package edgeform

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/lawzava/schematic/ui/form"
)

// ControlType is how a config field is edited.
type ControlType int

const (
	Select   ControlType = iota // one of the schema's enum values
	Checks                      // the provider's tables, as checkboxes
	ReadOnly                    // shown, edited only through the API
)

// Option is one choice of a control. Key tells the choices of one control
// apart in element IDs: for tables it is the table's position, because two
// names may differ only in characters an ID cannot hold ("sales.eu",
// "sales-eu").
type Option struct{ Value, Label, Key string }

// Control is one field of an edge config form.
type Control struct {
	Key, Path, Label, Help string
	Type                   ControlType
	Options                []Option
}

// The data-api capability and its fields (kinds.edgeSchema).
const (
	DataAPI   = "data-api"
	keyMode   = "mode"
	keyTables = "tables"
	readWrite = "readwrite"
)

// ParseSchemas reads the edge config schemas of GET /api/kinds
// ("edgeSchemas": [{id, version, schema}]), by capability.
func ParseSchemas(body []byte) (map[string]*form.Field, error) {
	var w struct {
		EdgeSchemas json.RawMessage `json:"edgeSchemas"`
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("edge schemas: %w", err)
	}
	if len(w.EdgeSchemas) == 0 {
		return nil, errors.New("edge schemas: the server sent none")
	}
	return form.ParseKinds(w.EdgeSchemas)
}

// Form lists the controls the edge schema of a capability asks for, in schema
// order with the tables first. tables are the names of the provider's tables.
// A data-api "tables" list becomes a checkbox list of those tables; an enum a
// select; anything else is shown read-only.
func Form(schema *form.Field, capability string, tables []string) []Control {
	if schema == nil {
		return nil
	}
	var out []Control
	for _, p := range schema.Props {
		c := Control{Key: p.Key, Path: p.Path, Label: p.Title, Help: p.Description}
		switch {
		case capability == DataAPI && p.Key == keyTables && p.Kind == form.Array:
			c.Type, c.Label = Checks, "Tables"
			for i, t := range tables {
				c.Options = append(c.Options, Option{t, t, strconv.Itoa(i)})
			}
		case p.Kind == form.Enum:
			c.Type = Select
			if capability == DataAPI && p.Key == keyMode {
				c.Label = "Access"
			}
			if !p.Required {
				c.Options = append(c.Options, Option{Value: "", Label: unsetLabel(capability, p)})
			}
			for _, v := range p.Options {
				c.Options = append(c.Options, Option{Value: v, Label: valueLabel(capability, p.Key, v)})
			}
		default:
			c.Type = ReadOnly
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b Control) int {
		return boolRank(a.Type != Checks) - boolRank(b.Type != Checks)
	})
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

var modeLabels = map[string]string{"read": "Read only", "write": "Write only", readWrite: "Read and write"}

func valueLabel(capability, key, v string) string {
	if capability == DataAPI && key == keyMode {
		if l, ok := modeLabels[v]; ok {
			return l
		}
	}
	return v
}

func unsetLabel(capability string, p *form.Field) string {
	switch {
	case capability == DataAPI && p.Key == keyMode:
		return "Not set: read only"
	case len(p.Default) > 0:
		return "Not set: " + strings.Trim(string(p.Default), `"`)
	}
	return "Not set"
}

// Draft is an edge config as the person edits it: the enum fields by key ("" is
// not set) and the table grant. AllTables is an omitted "tables" field: every
// table of the provider, also ones added later.
type Draft struct {
	Enums     map[string]string
	AllTables bool
	Tables    []string
	// HasTables says the schema has the table list, so the form shows it.
	HasTables bool
}

// FromConfig reads the fields of an edge config that the schema's controls
// edit.
func FromConfig(schema *form.Field, cfg json.RawMessage) Draft {
	d := Draft{Enums: map[string]string{}, AllTables: true}
	var obj map[string]json.RawMessage
	if len(cfg) > 0 {
		_ = json.Unmarshal(cfg, &obj)
	}
	if schema != nil {
		for _, p := range schema.Props {
			if p.Key == keyTables && p.Kind == form.Array {
				d.HasTables = true
			}
			if p.Kind != form.Enum {
				continue
			}
			// Every enum the form shows has a key, "" when unset: Grant sends
			// each of them.
			var s string
			_ = json.Unmarshal(obj[p.Key], &s)
			d.Enums[p.Key] = s
		}
	}
	if raw, ok := obj[keyTables]; ok && string(raw) != "null" {
		var t []string
		if json.Unmarshal(raw, &t) == nil {
			d.AllTables, d.Tables = false, append([]string{}, t...)
		}
	}
	return d
}

// NewDraft is the config the Link tool proposes for a new edge. A data-api
// edge starts as read and write on every table: a tester's frontend works at
// once, and the grant is explicit, shown and confirmed before it is sent. The
// meaning of an omitted field ({} reads only) does not change.
func NewDraft(schema *form.Field, capability string) Draft {
	d := FromConfig(schema, nil)
	if capability == DataAPI {
		d.Enums[keyMode] = readWrite
	}
	return d
}

// Clone returns a copy the caller may change.
func (d Draft) Clone() Draft {
	c := Draft{Enums: map[string]string{}, AllTables: d.AllTables, HasTables: d.HasTables}
	for k, v := range d.Enums {
		c.Enums[k] = v
	}
	if d.Tables != nil {
		c.Tables = append([]string{}, d.Tables...)
	}
	return c
}

// Config is the draft as a whole edge config, for edge.connect: unset fields
// are omitted.
func (d Draft) Config() json.RawMessage {
	obj := map[string]any{}
	for k, v := range d.Enums {
		if v != "" {
			obj[k] = v
		}
	}
	if !d.AllTables {
		obj[keyTables] = nonNil(d.Tables)
	}
	b, _ := json.Marshal(obj)
	return b
}

// Grant is the whole grant the form shows, as a merge patch for
// edge.configure: every enum field (null when unset) and the table list (null
// for "all tables"). It names each shown field even when the person did not
// change it, so the server's per-field conflict check covers the whole grant
// (review of #112, F6): the model claims every leaf of a patch, a null one
// too, whatever the old value (model.configTouches). Fields the form does not
// show are left alone.
func (d Draft) Grant() json.RawMessage {
	g := map[string]any{}
	for k, v := range d.Enums {
		if v == "" {
			g[k] = nil
		} else {
			g[k] = v
		}
	}
	switch {
	case !d.HasTables:
	case d.AllTables:
		g[keyTables] = nil
	default:
		g[keyTables] = nonNil(d.Tables)
	}
	b, _ := json.Marshal(g)
	return b
}

// Patch is the merge patch (RFC 7386) from server to d, for edge.configure,
// and whether there is anything to send. A field set back to "not set" or
// "all tables" is removed.
func (d Draft) Patch(server Draft) (json.RawMessage, bool) {
	patch := map[string]any{}
	keys := map[string]bool{}
	for k := range d.Enums {
		keys[k] = true
	}
	for k := range server.Enums {
		keys[k] = true
	}
	for k := range keys {
		if d.Enums[k] == server.Enums[k] {
			continue
		}
		if d.Enums[k] == "" {
			patch[k] = nil
		} else {
			patch[k] = d.Enums[k]
		}
	}
	if d.AllTables != server.AllTables || (!d.AllTables && !sameTables(d.Tables, server.Tables)) {
		if d.AllTables {
			patch[keyTables] = nil
		} else {
			patch[keyTables] = nonNil(d.Tables)
		}
	}
	if len(patch) == 0 {
		return nil, false
	}
	b, _ := json.Marshal(patch)
	return b, true
}

func nonNil(t []string) []string {
	if t == nil {
		return []string{}
	}
	return t
}

// sameTables compares two table lists as sets of names. The compiler matches
// table names without ASCII case (SameTable), so such a case change is no
// change.
func sameTables(a, b []string) bool {
	norm := func(l []string) []string {
		out := make([]string, len(l))
		for i, s := range l {
			out[i] = foldName(s)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(norm(a), norm(b))
}

// SameTable reports whether two table names name the same table. It folds
// ASCII letters only, as the compiler does (kinds sqliteName, which follows
// SQLite): Unicode folding would join distinct tables such as "s" and "ſ".
// TestTableMatchingIsTheCompilers pins it to the compiler's answers.
func SameTable(a, b string) bool { return foldName(a) == foldName(b) }

func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

// Granted reports whether the draft grants the table.
func (d Draft) Granted(table string) bool {
	if d.AllTables {
		return true
	}
	for _, t := range d.Tables {
		if SameTable(t, table) {
			return true
		}
	}
	return false
}

// Summary says in one or two sentences what an edge from the block named from
// to the block named to grants. tables are the provider's table names.
func Summary(capability, from, to string, d Draft, tables []string) string {
	if capability != DataAPI {
		return from + " uses " + strings.ToLower(CapabilityLabel(capability)) + " from " + to + "."
	}
	var which string
	switch {
	case d.AllTables:
		which = "every table in " + to + ", also tables added later"
	case len(d.Tables) == 0:
		return from + " may use no table in " + to + " yet."
	default:
		// The provider's spelling and order, where it has the table.
		var names []string
		for _, t := range tables {
			if d.Granted(t) {
				names = append(names, t)
			}
		}
		for _, t := range d.Tables {
			if !slices.ContainsFunc(names, func(n string) bool { return SameTable(n, t) }) {
				names = append(names, t)
			}
		}
		which = andList(names) + " in " + to
	}
	switch d.Enums[keyMode] {
	case readWrite:
		return from + " may read and write " + which + "."
	case "write":
		return from + " may only write " + which + ". Reads are refused."
	default: // read, or not set: the compiler's default is read
		return from + " may only read " + which + ". Writes are refused."
	}
}

func andList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

var capabilityLabels = map[string]string{
	DataAPI: "Data access", "identity": "Sign-in", "invoke": "Calls", "events": "Events",
	"outbound": "Outbound calls", "objects": "Files", "http": "Web address",
}

// CapabilityLabel names a capability in plain words; an unknown one keeps its
// ID.
func CapabilityLabel(c string) string {
	if l, ok := capabilityLabels[c]; ok {
		return l
	}
	return c
}

// TableNames returns the table names of a data block's config, in its order.
func TableNames(data json.RawMessage) []string {
	var cfg struct {
		Tables []struct {
			Name string `json:"name"`
		} `json:"tables"`
	}
	if len(data) == 0 || json.Unmarshal(data, &cfg) != nil {
		return nil
	}
	var out []string
	for _, t := range cfg.Tables {
		out = append(out, t.Name)
	}
	return out
}
