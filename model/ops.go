package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// Op is one typed operation (section 6.1). The set is closed: the concrete
// types below are the operations. Ops are values; construct them as
// model.NodeAdd{...}.
type Op interface {
	// Type is the wire name, for example "node.add".
	Type() string

	semantic() bool    // bumps the revision and counts for the semantic hash
	check() error      // static validation, no database
	touches() []string // fields claimed, for conflict checks
	target() string    // ID of the entity created or acted on
	apply(a *applier) error
}

// Change is a batch of operations that applies atomically and produces at
// most one revision.
type Change struct {
	ProjectID string
	// BaseRevision is the revision the author read. The change is rejected
	// when a field it touches changed after this revision.
	BaseRevision int64
	// IdempotencyKey makes retries safe. It is required and scoped to the
	// project. Reusing a key with a different change is an error.
	IdempotencyKey string
	Actor          Actor
	// Rationale is a short why, recorded with the fields an LLM change sets.
	Rationale string
	Ops       []Op
}

// AsActor returns a copy of the change attributed to a different actor with a
// new idempotency key. Accepting an LLM proposal is
// AsActor(userActor, newKey), submitted with a fresh BaseRevision.
func (c Change) AsActor(a Actor, idempotencyKey string) Change {
	c.Actor = a
	c.IdempotencyKey = idempotencyKey
	return c
}

type wireOp struct {
	Type string          `json:"type"`
	Args json.RawMessage `json:"args"`
}

type wireChange struct {
	ProjectID      string   `json:"project"`
	BaseRevision   int64    `json:"baseRevision"`
	IdempotencyKey string   `json:"idempotencyKey"`
	Actor          Actor    `json:"actor"`
	Rationale      string   `json:"rationale,omitempty"`
	Ops            []wireOp `json:"ops"`
}

// MarshalJSON encodes ops as {"type": ..., "args": {...}}.
func (c Change) MarshalJSON() ([]byte, error) {
	w := wireChange{c.ProjectID, c.BaseRevision, c.IdempotencyKey, c.Actor, c.Rationale, make([]wireOp, len(c.Ops))}
	for i, op := range c.Ops {
		if op == nil {
			return nil, fmt.Errorf("%w: operation %d is nil", ErrInvalid, i)
		}
		args, err := json.Marshal(op)
		if err != nil {
			return nil, err
		}
		w.Ops[i] = wireOp{op.Type(), args}
	}
	return json.Marshal(w)
}

// UnmarshalJSON decodes what MarshalJSON writes.
func (c *Change) UnmarshalJSON(b []byte) error {
	var w wireChange
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	ops := make([]Op, len(w.Ops))
	for i, wo := range w.Ops {
		op, err := DecodeOp(wo.Type, wo.Args)
		if err != nil {
			return fmt.Errorf("operation %d: %w", i, err)
		}
		ops[i] = op
	}
	*c = Change{w.ProjectID, w.BaseRevision, w.IdempotencyKey, w.Actor, w.Rationale, ops}
	return nil
}

var opTypes = map[string]func() Op{}

func register[T Op](zero T) { opTypes[zero.Type()] = func() Op { var v T; return v } }

// OpTypes lists the wire names of every operation, sorted. The timeline words
// each one (ui/chromemodel), and its test iterates this list.
func OpTypes() []string {
	out := make([]string, 0, len(opTypes))
	for t := range opTypes {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func init() {
	register(NodeAdd{})
	register(NodeRemove{})
	register(NodeRename{})
	register(NodeConfigure{})
	register(NodeSetIntent{})
	register(NoteAdd{})
	register(NoteResolve{})
	register(InkAdd{})
	register(InkRemove{})
	register(EdgeConnect{})
	register(EdgeConfigure{})
	register(EdgeDisconnect{})
	register(FieldReset{})
	register(LayoutSet{})
}

// DecodeOp decodes the args of the operation named typ.
func DecodeOp(typ string, args json.RawMessage) (Op, error) {
	mk, ok := opTypes[typ]
	if !ok {
		return nil, fmt.Errorf("%w: unknown operation type %q", ErrInvalid, typ)
	}
	// Decode into a pointer to a fresh value of the concrete type.
	return decodeInto(mk(), args)
}

// The operations. IDs may be left empty to have the store generate them; set
// them when a later operation in the same change must refer to the entity.

// NodeAdd adds a block (no Parent) or an L1 node (Parent).
type NodeAdd struct {
	ID          string          `json:"id,omitempty"`
	Kind        string          `json:"kind"`
	KindVersion int             `json:"kindVersion,omitempty"` // default 1
	Parent      string          `json:"parent,omitempty"`
	Slug        string          `json:"slug"`
	DisplayName string          `json:"displayName,omitempty"` // default: the slug
	Config      json.RawMessage `json:"config,omitempty"`      // JSON object, default {}
}

// NodeRemove removes a node with its children, edges, notes and layout.
type NodeRemove struct {
	ID string `json:"id"`
}

// NodeRename changes slug and display name. The ID never changes. An empty
// DisplayName keeps the current one.
type NodeRename struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName,omitempty"`
}

// NodeConfigure applies a JSON merge patch (RFC 7386) to the node's config.
type NodeConfigure struct {
	ID    string          `json:"id"`
	Patch json.RawMessage `json:"patch"`
}

// NodeSetIntent sets the intent text of a node (decision #36).
type NodeSetIntent struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// NoteAdd appends a note to a node's thread. Not semantic.
type NoteAdd struct {
	ID     string `json:"id,omitempty"`
	NodeID string `json:"node"`
	Body   string `json:"body"`
}

// NoteResolve marks a note resolved. Not semantic.
type NoteResolve struct {
	ID string `json:"id"`
}

// InkAdd adds a pen annotation (decision #35). Strokes is any JSON value.
// Not semantic.
type InkAdd struct {
	ID      string          `json:"id,omitempty"`
	Strokes json.RawMessage `json:"strokes"`
}

// InkRemove removes a pen annotation. Not semantic.
type InkRemove struct {
	ID string `json:"id"`
}

// EdgeConnect adds an edge from a consumer port to a provider port.
type EdgeConnect struct {
	ID       string          `json:"id,omitempty"`
	From     string          `json:"from"`
	FromPort string          `json:"fromPort"`
	To       string          `json:"to"`
	ToPort   string          `json:"toPort"`
	Config   json.RawMessage `json:"config,omitempty"`
}

// EdgeConfigure applies a JSON merge patch to an edge's config.
type EdgeConfigure struct {
	ID    string          `json:"id"`
	Patch json.RawMessage `json:"patch"`
}

// EdgeDisconnect removes an edge.
type EdgeDisconnect struct {
	ID string `json:"id"`
}

// FieldReset restores the value a user or agent choice replaced (section 5,
// rule 3). OwnerID is a node or edge; Path is a JSON pointer into its config.
type FieldReset struct {
	OwnerID string `json:"owner"`
	Path    string `json:"path"`
}

// LayoutSet sets a node's position, size and collapse state. Not semantic.
type LayoutSet struct {
	NodeID    string  `json:"node"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	Collapsed bool    `json:"collapsed,omitempty"`
}

func (NodeAdd) Type() string        { return "node.add" }
func (NodeRemove) Type() string     { return "node.remove" }
func (NodeRename) Type() string     { return "node.rename" }
func (NodeConfigure) Type() string  { return "node.configure" }
func (NodeSetIntent) Type() string  { return "node.setIntent" }
func (NoteAdd) Type() string        { return "note.add" }
func (NoteResolve) Type() string    { return "note.resolve" }
func (InkAdd) Type() string         { return "ink.add" }
func (InkRemove) Type() string      { return "ink.remove" }
func (EdgeConnect) Type() string    { return "edge.connect" }
func (EdgeConfigure) Type() string  { return "edge.configure" }
func (EdgeDisconnect) Type() string { return "edge.disconnect" }
func (FieldReset) Type() string     { return "field.reset" }
func (LayoutSet) Type() string      { return "layout.set" }

// Semantic operations change the model that is hashed and compiled, and bump
// the revision. Notes, ink and layout do not (sections 6.2 and 6.3). Whether
// notes should be semantic is an open item in the design; they are not.
func (NodeAdd) semantic() bool        { return true }
func (NodeRemove) semantic() bool     { return true }
func (NodeRename) semantic() bool     { return true }
func (NodeConfigure) semantic() bool  { return true }
func (NodeSetIntent) semantic() bool  { return true }
func (NoteAdd) semantic() bool        { return false }
func (NoteResolve) semantic() bool    { return false }
func (InkAdd) semantic() bool         { return false }
func (InkRemove) semantic() bool      { return false }
func (EdgeConnect) semantic() bool    { return true }
func (EdgeConfigure) semantic() bool  { return true }
func (EdgeDisconnect) semantic() bool { return true }
func (FieldReset) semantic() bool     { return true }
func (LayoutSet) semantic() bool      { return false }

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func checkNewID(id string) error {
	if id == "" {
		return nil
	}
	if err := checkID(id); err != nil {
		return fmt.Errorf("%w: id %q: %v", ErrInvalid, id, err)
	}
	return nil
}

func checkRef(what, id string) error {
	if err := checkID(id); err != nil {
		return fmt.Errorf("%w: %s %q: %v", ErrInvalid, what, id, err)
	}
	return nil
}

func checkObject(what string, raw json.RawMessage) error {
	if _, err := parseObject(raw); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrInvalid, what, err)
	}
	return nil
}

func checkPatch(raw json.RawMessage) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return fmt.Errorf("%w: empty patch", ErrInvalid)
	}
	return checkObject("patch", raw)
}

func checkSlug(s string) error {
	if !slugRE.MatchString(s) {
		return fmt.Errorf("%w: slug %q must match %s", ErrInvalid, s, slugRE)
	}
	return nil
}

func (o NodeAdd) check() error {
	if err := checkNewID(o.ID); err != nil {
		return err
	}
	if o.Parent != "" {
		if err := checkRef("parent", o.Parent); err != nil {
			return err
		}
	}
	if o.Kind == "" {
		return fmt.Errorf("%w: node.add needs a kind", ErrInvalid)
	}
	if o.KindVersion < 0 {
		return fmt.Errorf("%w: negative kind version", ErrInvalid)
	}
	if err := checkSlug(o.Slug); err != nil {
		return err
	}
	return checkObject("config", o.Config)
}

func (o NodeRemove) check() error { return checkRef("node", o.ID) }

func (o NodeRename) check() error {
	if err := checkRef("node", o.ID); err != nil {
		return err
	}
	return checkSlug(o.Slug)
}

func (o NodeConfigure) check() error {
	if err := checkRef("node", o.ID); err != nil {
		return err
	}
	return checkPatch(o.Patch)
}

func (o NodeSetIntent) check() error { return checkRef("node", o.ID) }

func (o NoteAdd) check() error {
	if err := checkNewID(o.ID); err != nil {
		return err
	}
	if err := checkRef("node", o.NodeID); err != nil {
		return err
	}
	if strings.TrimSpace(o.Body) == "" {
		return fmt.Errorf("%w: empty note", ErrInvalid)
	}
	return nil
}

func (o NoteResolve) check() error { return checkRef("note", o.ID) }

func (o InkAdd) check() error {
	if err := checkNewID(o.ID); err != nil {
		return err
	}
	if _, err := decodeJSON(o.Strokes); err != nil {
		return fmt.Errorf("%w: strokes: %v", ErrInvalid, err)
	}
	return nil
}

func (o InkRemove) check() error { return checkRef("ink", o.ID) }

func (o EdgeConnect) check() error {
	if err := checkNewID(o.ID); err != nil {
		return err
	}
	if err := checkRef("from node", o.From); err != nil {
		return err
	}
	if err := checkRef("to node", o.To); err != nil {
		return err
	}
	if o.FromPort == "" || o.ToPort == "" {
		return fmt.Errorf("%w: edge.connect needs both ports", ErrInvalid)
	}
	return checkObject("config", o.Config)
}

func (o EdgeConfigure) check() error {
	if err := checkRef("edge", o.ID); err != nil {
		return err
	}
	return checkPatch(o.Patch)
}

func (o EdgeDisconnect) check() error { return checkRef("edge", o.ID) }

func (o FieldReset) check() error {
	if err := checkRef("owner", o.OwnerID); err != nil {
		return err
	}
	if _, err := splitPointer(o.Path); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

func (o LayoutSet) check() error {
	if err := checkRef("node", o.NodeID); err != nil {
		return err
	}
	for _, v := range []float64{o.X, o.Y, o.W, o.H} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("%w: layout values must be finite", ErrInvalid)
		}
	}
	return nil
}

// Touch keys name what an operation changes, for per-field conflict checks:
//
//	n/<id>                 the node itself (add, remove)
//	n/<id>/name            slug and display name
//	n/<id>/intent
//	n/<id>/config<ptr>     a config field by JSON pointer
//	e/<id>, e/<id>/config<ptr>
//
// Two touches conflict when one is equal to, or an ancestor of, the other.
func nodeKey(id string) string { return "n/" + id }
func edgeKey(id string) string { return "e/" + id }

func configTouches(prefix string, patch json.RawMessage) []string {
	v, err := decodeJSON(patch)
	if err != nil {
		return []string{prefix + "/config"}
	}
	var out []string
	for _, l := range patchLeaves(v) {
		out = append(out, prefix+"/config"+l.Path)
	}
	return out
}

func (o NodeAdd) touches() []string       { return idKeys(nodeKey, o.ID) }
func (o NodeRemove) touches() []string    { return []string{nodeKey(o.ID)} }
func (o NodeRename) touches() []string    { return []string{nodeKey(o.ID) + "/name"} }
func (o NodeSetIntent) touches() []string { return []string{nodeKey(o.ID) + "/intent"} }
func (o NodeConfigure) touches() []string { return configTouches(nodeKey(o.ID), o.Patch) }
func (o EdgeConnect) touches() []string   { return idKeys(edgeKey, o.ID) }
func (o EdgeConfigure) touches() []string { return configTouches(edgeKey(o.ID), o.Patch) }
func (o EdgeDisconnect) touches() []string {
	return []string{edgeKey(o.ID)}
}

// FieldReset knows only the owner's ID, not whether it is a node or an edge;
// apply returns the real keys.
func (o FieldReset) touches() []string { return nil }

func (NoteAdd) touches() []string     { return nil }
func (NoteResolve) touches() []string { return nil }
func (InkAdd) touches() []string      { return nil }
func (InkRemove) touches() []string   { return nil }
func (LayoutSet) touches() []string   { return nil }

func (o NodeAdd) target() string        { return o.ID }
func (o NodeRemove) target() string     { return o.ID }
func (o NodeRename) target() string     { return o.ID }
func (o NodeConfigure) target() string  { return o.ID }
func (o NodeSetIntent) target() string  { return o.ID }
func (o NoteAdd) target() string        { return o.ID }
func (o NoteResolve) target() string    { return o.ID }
func (o InkAdd) target() string         { return o.ID }
func (o InkRemove) target() string      { return o.ID }
func (o EdgeConnect) target() string    { return o.ID }
func (o EdgeConfigure) target() string  { return o.ID }
func (o EdgeDisconnect) target() string { return o.ID }
func (o FieldReset) target() string     { return o.OwnerID }
func (o LayoutSet) target() string      { return o.NodeID }

// decodeInto decodes args strictly into a new value of op's concrete type.
func decodeInto(op Op, args json.RawMessage) (Op, error) {
	ptr := reflect.New(reflect.TypeOf(op))
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(ptr.Interface()); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrInvalid, op.Type(), err)
	}
	return ptr.Elem().Interface().(Op), nil
}

// idKeys returns the key of a new entity, or nothing while its ID is still to
// be generated: nobody else can have touched it.
func idKeys(key func(string) string, id string) []string {
	if id == "" {
		return nil
	}
	return []string{key(id)}
}
