// Package reconcile defines the adapter contract over compiler resources only.
package reconcile

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
)

type Safety int

const (
	Safe Safety = iota
	Disruptive
	Destructive
)

func (s Safety) String() string {
	switch s {
	case Safe:
		return "safe"
	case Disruptive:
		return "disruptive"
	case Destructive:
		return "destructive"
	default:
		return "unknown"
	}
}

type Step struct {
	Key    string
	Action string
	Safety Safety
	Detail string
	SQL    []string
	// Description, when set, words the step from the planning snapshot.
	Description string `json:",omitempty"`
	// Guard binds approval to this step only, not to a filtered-out step.
	Guard string `json:",omitempty"`
}

type Plan struct {
	Env   string
	Steps []Step
	// Guard is an opaque adapter fingerprint. Callers must preserve it when
	// selecting or reordering steps, including across serialization.
	Guard string
}

func (p Plan) Destructive() bool {
	for _, s := range p.Steps {
		if s.Safety == Destructive {
			return true
		}
	}
	return false
}

// ResourceErrors reports the resources an adapter could not plan or apply, by
// resource key, when its unit of failure is one resource (a static site). Plan
// returns it with a plan for every other resource; Apply returns it after it
// applied every other step. A failed resource keeps what it ran before. A
// caller that needs all-or-nothing treats it like any other error. Messages
// are shown to the user, so they hold no host paths.
type ResourceErrors map[string]error

func (e ResourceErrors) Error() string {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+e[k].Error())
	}
	return strings.Join(parts, "; ")
}

// ErrStalePlan means a guard changed and the adapter applied nothing.
var ErrStalePlan = errors.New("stale plan")

// Preflighter checks guards before any adapter applies. It cannot replace
// the check inside Apply: writes may still arrive between the two.
type Preflighter interface {
	Preflight(context.Context, string, Plan) error
}

// Adapter consumes the applicable resources from a compiled ResourceGraph.
// Apply must reject destructive plans unless confirmDestructive is true.
type Adapter interface {
	Kinds() []string
	Observe(ctx context.Context, env string) ([]compile.Resource, error)
	Plan(ctx context.Context, env string, desired []compile.Resource) (Plan, error)
	Apply(ctx context.Context, env string, p Plan, confirmDestructive bool) error
}
