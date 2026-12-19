package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ActorType says who made a change (decision #36).
type ActorType string

const (
	ActorUser   ActorType = "user"
	ActorAgent  ActorType = "agent" // MCP or HTTP API client
	ActorLLM    ActorType = "llm"   // the in-app, edit-time LLM
	ActorSystem ActorType = "system"
)

func (t ActorType) valid() bool {
	switch t {
	case ActorUser, ActorAgent, ActorLLM, ActorSystem:
		return true
	}
	return false
}

// Actor attributes a change. ID names the person, tool or model. Session
// separates concurrent sessions of the same actor, for example two Claude
// sessions or two browser tabs. An agent must carry a session.
type Actor struct {
	Type    ActorType `json:"type"`
	ID      string    `json:"id,omitempty"`
	Session string    `json:"session,omitempty"`
}

func (a Actor) check() error {
	if !a.Type.valid() {
		return fmt.Errorf("%w: actor type %q", ErrInvalid, a.Type)
	}
	if a.Type == ActorAgent && a.Session == "" {
		return fmt.Errorf("%w: an agent actor needs a session", ErrInvalid)
	}
	return nil
}

// Source says where a config field value came from (section 5).
type Source string

const (
	SourceDefault Source = "default"
	SourceLLM     Source = "llm"
	SourceUser    Source = "user"
	SourceAgent   Source = "agent"
)

// pinned reports whether the LLM may not overwrite a field with this source.
func (s Source) pinned() bool { return s == SourceUser || s == SourceAgent }

func sourceOf(t ActorType) Source {
	switch t {
	case ActorUser:
		return SourceUser
	case ActorAgent:
		return SourceAgent
	case ActorLLM:
		return SourceLLM
	}
	return SourceDefault
}

// Errors. Use errors.Is; the concrete errors carry detail.
var (
	// ErrInvalid marks a malformed change or a rejected value.
	ErrInvalid = errors.New("model: invalid")
	// ErrNotFound marks a missing project, node, edge, note or ink stroke.
	ErrNotFound = errors.New("model: not found")
	// ErrDuplicate marks an ID or slug that is already taken.
	ErrDuplicate = errors.New("model: duplicate")
	// ErrConflict marks a change whose fields changed after its base revision.
	ErrConflict = errors.New("model: conflict")
	// ErrPinned marks an LLM change that touches a user or agent field. It is
	// returned as *ProposalError.
	ErrPinned = errors.New("model: field pinned by user or agent")
	// ErrIdempotencyMismatch marks an idempotency key reused for a different
	// change.
	ErrIdempotencyMismatch = errors.New("model: idempotency key reused for a different change")
)

// ConflictError is returned when a change touches a field that another
// accepted change modified after BaseRevision.
type ConflictError struct {
	BaseRevision int64
	Head         int64
	// Fields lists the contested fields as stable keys such as
	// "n/<id>/config/db/engine" or "n/<id>/intent".
	Fields []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("model: conflict: base revision %d, head %d, changed since: %s",
		e.BaseRevision, e.Head, strings.Join(e.Fields, ", "))
}

func (e *ConflictError) Is(target error) bool { return target == ErrConflict }

// FieldRef names one config field.
type FieldRef struct {
	OwnerID string `json:"ownerId"`
	Path    string `json:"path"` // JSON pointer into the config
	Source  Source `json:"source"`
}

// ProposalError is returned instead of applying an LLM change that touches
// fields set by a user or agent (section 5, rule 2). Nothing was written.
// The caller can show Change as a proposal; a person accepts it by submitting
// the same operations as a user (Change.AsActor).
type ProposalError struct {
	Change Change
	Fields []FieldRef
}

func (e *ProposalError) Error() string {
	var parts []string
	for _, f := range e.Fields {
		parts = append(parts, fmt.Sprintf("%s%s (%s)", f.OwnerID, f.Path, f.Source))
	}
	return "model: llm change rejected as a proposal, pinned fields: " + strings.Join(parts, ", ")
}

func (e *ProposalError) Is(target error) bool { return target == ErrPinned }

// Project is one model.
type Project struct {
	ID           string
	Name         string
	HeadRevision int64
	CreatedAt    string
}

// Node is a block or an L1 node.
type Node struct {
	ID          string          `json:"id"`
	ProjectID   string          `json:"-"`
	ParentID    string          `json:"parent,omitempty"`
	Kind        string          `json:"kind"`
	KindVersion int             `json:"kindVersion"`
	Slug        string          `json:"slug"`
	DisplayName string          `json:"displayName"`
	Intent      string          `json:"intent"`
	Config      json.RawMessage `json:"config"`
}

// Edge connects a consumer port to a provider port.
type Edge struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"-"`
	FromNode  string          `json:"from"`
	FromPort  string          `json:"fromPort"`
	ToNode    string          `json:"to"`
	ToPort    string          `json:"toPort"`
	Config    json.RawMessage `json:"config"`
}

// Snapshot is the semantic model at the head revision: everything that is
// hashed and compiled, and nothing presentational. Nodes and edges are sorted
// by ID.
type Snapshot struct {
	ProjectID string `json:"project"`
	Revision  int64  `json:"revision"`
	Nodes     []Node `json:"nodes"`
	Edges     []Edge `json:"edges"`
}

// Note is one entry in a node's notes thread.
type Note struct {
	ID        string
	NodeID    string
	Actor     Actor
	Body      string
	CreatedAt string
	Resolved  bool
}

// Layout is a node's position, size and collapse state. Not semantic.
type Layout struct {
	NodeID    string  `json:"node"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	Collapsed bool    `json:"collapsed"`
}

// Ink is one pen annotation. Not semantic. Strokes is opaque JSON; its
// encoding belongs to the UI.
type Ink struct {
	ID      string          `json:"id"`
	Strokes json.RawMessage `json:"strokes"`
}

// Replaced remembers the value a user or agent choice displaced, so that
// reset can restore it.
type Replaced struct {
	Present   bool            `json:"present"` // false: the field did not exist
	Value     json.RawMessage `json:"value,omitempty"`
	Source    Source          `json:"source"`
	Rationale string          `json:"rationale,omitempty"`
	// Subtree holds the provenance rows below this path that the choice
	// swallowed, for example when a user replaces or deletes an object whose
	// fields had their own sources. Reset restores them with the value.
	Subtree []ReplacedField `json:"subtree,omitempty"`
	// Anchor marks a user or agent row kept at the path of an id-keyed list
	// after its items got rows of their own (idarrays.go): the choice
	// replaced a value that was no such list (null, a scalar, a list without
	// ids), so only this row can reset the whole list to it. An anchor pins
	// writes of the list as a whole, not writes into its items.
	Anchor bool `json:"anchor,omitempty"`
}

// ReplacedField is one provenance row saved in Replaced.Subtree.
type ReplacedField struct {
	Path      string    `json:"path"`
	Source    Source    `json:"source"`
	OpID      int64     `json:"op"`
	Rationale string    `json:"rationale,omitempty"`
	Replaced  *Replaced `json:"replaced,omitempty"`
}

// FieldSource is the provenance of one config field.
type FieldSource struct {
	OwnerID   string
	Path      string // JSON pointer into the config
	Source    Source
	OpID      int64
	Rationale string
	Replaced  *Replaced
}

// OpRecord is one row of the op log, the data behind the timeline.
type OpRecord struct {
	ID             int64
	ProjectID      string
	ChangeID       string
	Actor          Actor
	Type           string
	Payload        json.RawMessage
	BaseRevision   int64
	ResultRevision int64
	IdempotencyKey string
	CreatedAt      string
}
