// Package compile computes desired in-process resources without I/O, a clock,
// or global state. Model/store conversion belongs to the caller.
package compile

import "encoding/json"

// StackVersion is the newest stack this binary defines (see stack.go). A caller
// must supply the environment's pin; an unknown pin never silently upgrades.
const StackVersion = "mvp2-v1"

type Stack struct {
	Version  string   `json:"version"`
	Settings Settings `json:"settings"`
}

// Settings are curated inputs, not arbitrary runtime or secret configuration.
// Empty prefixes use /draft and /prod respectively.
type Settings struct {
	DraftPathPrefix string `json:"draftPathPrefix,omitempty"`
	ProdPathPrefix  string `json:"prodPathPrefix,omitempty"`
}

// EnvView contains only non-secret values. Static sites receive their names;
// the runtime supplies values through /config.json, outside the static artifact.
type EnvView struct {
	Name   string            `json:"name"`
	Values map[string]string `json:"values,omitempty"`
}

// Node and Edge deliberately duplicate only the pure model inputs: importing
// model would transitively import its SQLite store. Convert at the caller.
type Node struct {
	ID          string          `json:"id"`
	ParentID    string          `json:"parent,omitempty"`
	Kind        string          `json:"kind"`
	KindVersion int             `json:"kindVersion"`
	Slug        string          `json:"slug"`
	Config      json.RawMessage `json:"config"`
}

type Edge struct {
	ID       string          `json:"id"`
	FromNode string          `json:"from"`
	FromPort string          `json:"fromPort"`
	ToNode   string          `json:"to"`
	ToPort   string          `json:"toPort"`
	Config   json.RawMessage `json:"config"`
}

type Snapshot struct {
	ProjectID string `json:"project"`
	Revision  int64  `json:"revision"`
	Nodes     []Node `json:"nodes"`
	Edges     []Edge `json:"edges"`
	// Registry is an explicit pure dependency, normally kinds.New(). It is
	// excluded from semantic data; there is no second catalog or global registry.
	Registry Registry `json:"-"`
}

type ModelView interface {
	Node(string) (Node, bool)
	Edges() []Edge
}

// Registry dispatches to the registered Kind.Compile after schema, placement,
// and edge validation. Implementations must be pure, safe for concurrent reads,
// and must not retain or mutate inputs.
type Registry interface {
	CompileNode(Node, ModelView, Stack, EnvView) ([]Resource, error)
}

type Safety struct {
	DataBearing bool `json:"dataBearing,omitempty"`
}

type Resource struct {
	Key    string          `json:"key"`
	Kind   string          `json:"kind"`
	Owner  string          `json:"owner"`
	Spec   json.RawMessage `json:"spec"`
	Safety *Safety         `json:"safety,omitempty"`
	// DependsOn is the kind's assembly input. ResourceGraph.Edges is the
	// authoritative serialized dependency list (From depends on To).
	DependsOn []string `json:"-"`
	// Incomplete, when set, says the block is still being edited and cannot
	// emit this resource yet (a table without a column), in words for the
	// user. Spec may then be empty. Compile moves the resource, and every
	// resource that depends on it, to ResourceGraph.Incomplete.
	Incomplete string `json:"-"`
}

// Incomplete is a resource that a block cannot emit yet. It is a normal
// editing state, not a problem: the graph holds everything else. A caller
// applying the graph must keep what an incomplete resource deployed before
// (never prune it) and must not promote a graph that has any.
type Incomplete struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`
	Owner string `json:"owner"`
	// Message says what is missing, for the user.
	Message string `json:"message"`
	// WaitsFor is the incomplete resource this one depends on, directly or
	// through others; empty when this resource is incomplete itself.
	WaitsFor string  `json:"waitsFor,omitempty"`
	Safety   *Safety `json:"safety,omitempty"`
}

type Dependency struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type ResourceGraph struct {
	ProjectID    string       `json:"project"`
	Environment  string       `json:"environment"`
	StackVersion string       `json:"stackVersion"`
	Resources    []Resource   `json:"resources"`
	Edges        []Dependency `json:"edges"`
	// Incomplete lists, sorted by key, the resources left out of Resources
	// and Edges because a block is still being edited.
	Incomplete []Incomplete `json:"incomplete,omitempty"`
}

type Problem struct {
	NodeID  string `json:"nodeId,omitempty"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}
