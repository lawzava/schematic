// Package kinds defines the canvas catalog and derives schemas, palette entries,
// and model validation from a single registry. It performs no I/O.
package kinds

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

type Layer string

const (
	System  Layer = "system"
	Content Layer = "content"
)

type Direction string

const (
	Consume Direction = "consume"
	Provide Direction = "provide"
)

// Port IDs are local to a kind. Capability names identify compatible ports.
type Port struct {
	ID         string    `json:"id"`
	Capability string    `json:"capability"`
	Direction  Direction `json:"direction"`
}

// Problem is ready to display on the canvas, optionally attached to a node.
type Problem struct {
	NodeID  string `json:"nodeId,omitempty"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

// ModelView is the model's read-only transaction view.
type ModelView = model.ModelView

type emptyModelView struct{}

func (emptyModelView) Node(string) (model.Node, bool) { return model.Node{}, false }
func (emptyModelView) Edges() []model.Edge            { return nil }

// Kind is the catalog contract. Definitions, validation, and compilation must
// be pure and deterministic.
type Kind interface {
	ID() string
	Version() int
	DisplayName() string
	Layer() Layer
	AllowedParents() []string
	Ports() []Port
	Schema() *jsonschema.Schema
	Migrate(from int, cfg json.RawMessage) (json.RawMessage, error)
	Validate(n model.Node, m ModelView) []Problem
	Compile(n model.Node, m ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error)
}

// Definition is a declarative Kind with an optional semantic validation hook.
// Registry performs schema validation before calling Check.
type Definition struct {
	KindID          string
	KindVersion     int
	Name            string
	KindLayer       Layer
	Parents         []string
	PortDefinitions []Port
	ConfigSchema    *jsonschema.Schema
	Check           func(model.Node, ModelView) []Problem
	// Rewrite, when set, returns the config to store after Check passes,
	// for example a ref that follows a renamed column. Nil keeps the config.
	Rewrite func(model.Node, ModelView) (json.RawMessage, error)
	Build   func(model.Node, ModelView, compile.Stack, compile.EnvView) ([]compile.Resource, error)
}

func (d Definition) ID() string                 { return d.KindID }
func (d Definition) Version() int               { return d.KindVersion }
func (d Definition) DisplayName() string        { return d.Name }
func (d Definition) Layer() Layer               { return d.KindLayer }
func (d Definition) AllowedParents() []string   { return slices.Clone(d.Parents) }
func (d Definition) Ports() []Port              { return slices.Clone(d.PortDefinitions) }
func (d Definition) Schema() *jsonschema.Schema { return d.ConfigSchema }
func (d Definition) Validate(n model.Node, m ModelView) []Problem {
	if d.Check != nil {
		return d.Check(n, m)
	}
	return nil
}

// rewriter is the optional Rewrite hook as the validator sees it.
type rewriter interface {
	rewrite(n model.Node, m ModelView) (json.RawMessage, error)
}

func (d Definition) rewrite(n model.Node, m ModelView) (json.RawMessage, error) {
	if d.Rewrite != nil {
		return d.Rewrite(n, m)
	}
	return n.Config, nil
}

// Compile emits no resources for kinds whose runtime implementation is deferred
// (users, integrations, and flow/code steps in MVP 2).
func (d Definition) Compile(n model.Node, m ModelView, s compile.Stack, env compile.EnvView) ([]compile.Resource, error) {
	if d.Build != nil {
		return d.Build(n, m, s, env)
	}
	return nil, nil
}

// Migrate only copies the current version. Historical migrations belong to the
// MVP that introduces a new schema version; unsupported versions fail closed.
func (d Definition) Migrate(from int, cfg json.RawMessage) (json.RawMessage, error) {
	if from != d.Version() {
		return nil, fmt.Errorf("Kind %q cannot migrate version %d to %d.", d.ID(), from, d.Version())
	}
	return slices.Clone(cfg), nil
}
