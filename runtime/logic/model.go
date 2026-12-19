package logic

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/internal/calllink"
	"github.com/lawzava/schematic/internal/routepath"
	appruntime "github.com/lawzava/schematic/runtime"
	"github.com/lawzava/schematic/runtime/integration"
)

// Model is the executor's view of a compiled resource graph: every logic block
// with its triggers, steps and links. It is immutable once built.
type Model struct {
	Logics map[string]*Block
	// routes maps an HTTP route resource key to its trigger.
	routes map[string]*Trigger
	// tables maps a table name to the ID of the data block that owns it.
	tables map[string]string
	exprs  *exprCache
	// Integrations maps an integration block ID to its compiled preset
	// (runtime/integration). A call reaches one only over a link.
	Integrations map[string]integration.Preset
	// generation numbers the published model (Executor.Swap sets it).
	generation uint64
}

// Block is one logic block.
type Block struct {
	ID, Slug string
	Retries  int
	// TimeoutSeconds bounds one run, retries included.
	TimeoutSeconds int
	Links          []Link
	Triggers       map[string]*Trigger // by node ID
	Steps          map[string]*Step    // by node ID
	// next maps "node\x00port" to the steps that take that output as input.
	next map[string][]*Step
}

// Link is an edge from the logic block to a block it may call.
type Link struct {
	Edge, Port, Target, Slug, Kind string
}

// Trigger kinds.
const (
	TriggerHTTP     = "trigger.http"
	TriggerEvent    = "trigger.event"
	TriggerSchedule = "trigger.schedule"
)

// Trigger is a starting point of a graph. Which fields are set depends on Kind.
type Trigger struct {
	ID, Logic, Kind string
	Slug            string
	// HTTP. Path is the route's full path; pattern is set when it has {name}
	// segments, whose values reach the graph as trigger.params.
	RouteKey, Method, Path string
	pattern                *routepath.Pattern
	// Event
	Event, Source string
	// Schedule
	Cron, Timezone string
}

// Step is one node of the flow.
type Step struct {
	ID, Slug, Kind string
	Config         json.RawMessage
	From           []Ref
}

// Ref names an output of a node: its out port, or true and false for a
// condition.
type Ref struct{ Node, Port string }

// ParseGraph builds the model from the compiled resources. It reads the
// resource kinds that kinds/compile_logic.go and the trigger compilers emit and
// ignores everything else.
func ParseGraph(g compile.ResourceGraph) (*Model, error) {
	m := &Model{Logics: map[string]*Block{}, routes: map[string]*Trigger{}, tables: map[string]string{}, exprs: &exprCache{}, Integrations: map[string]integration.Preset{}}
	_, tables, err := appruntime.ParseGraph(g)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		m.tables[t.Name] = t.Data
	}
	block := func(id string) *Block {
		b := m.Logics[id]
		if b == nil {
			b = &Block{ID: id, Triggers: map[string]*Trigger{}, Steps: map[string]*Step{}, next: map[string][]*Step{}}
			m.Logics[id] = b
		}
		return b
	}
	for _, r := range g.Resources {
		switch r.Kind {
		case "logic.graph":
			var s struct {
				Logic, Slug    string
				Retries        int
				TimeoutSeconds int
				Links          []Link
			}
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			b := block(r.Owner)
			b.Slug, b.Retries, b.TimeoutSeconds, b.Links = s.Slug, max(s.Retries, 0), s.TimeoutSeconds, s.Links
		case "integration.preset":
			p, err := integration.ParseResource(r.Spec)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			m.Integrations[p.ID] = p
		case "logic.step":
			var s struct {
				Node, Slug, Kind string
				Config           json.RawMessage
				From             []Ref
			}
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			block(r.Owner).Steps[s.Node] = &Step{ID: s.Node, Slug: s.Slug, Kind: s.Kind, Config: s.Config, From: s.From}
		case "route":
			var s struct{ Logic, Trigger, Slug, Method, PathPrefix string }
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			if s.Logic == "" {
				continue // a static site route
			}
			t := &Trigger{ID: s.Trigger, Slug: s.Slug, Logic: s.Logic, Kind: TriggerHTTP, RouteKey: r.Key, Method: s.Method, Path: s.PathPrefix}
			if routepath.HasBraces(s.PathPrefix) {
				p, err := routepath.Parse(s.PathPrefix)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", r.Key, err)
				}
				t.pattern = &p
			}
			block(r.Owner).Triggers[t.ID] = t
			m.routes[r.Key] = t
		case "event.trigger":
			var s struct{ Logic, Trigger, Slug, Event, Source string }
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			block(r.Owner).Triggers[s.Trigger] = &Trigger{ID: s.Trigger, Slug: s.Slug, Logic: s.Logic, Kind: TriggerEvent, Event: s.Event, Source: s.Source}
		case "schedule":
			var s struct{ Logic, Trigger, Slug, Cron, Tz string }
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			block(r.Owner).Triggers[s.Trigger] = &Trigger{ID: s.Trigger, Slug: s.Slug, Logic: s.Logic, Kind: TriggerSchedule, Cron: s.Cron, Timezone: s.Tz}
		}
	}
	for _, b := range m.Logics {
		for _, s := range b.Steps {
			for _, from := range s.From {
				key := from.Node + "\x00" + from.Port
				b.next[key] = append(b.next[key], s)
			}
		}
		for _, steps := range b.next {
			slices.SortFunc(steps, func(a, c *Step) int { return cmp.Compare(a.ID, c.ID) })
		}
	}
	return m, nil
}

// Find returns a block by ID or slug.
func (m *Model) find(idOrSlug string) *Block {
	if b := m.Logics[idOrSlug]; b != nil {
		return b
	}
	for _, b := range m.Logics {
		if b.Slug == idOrSlug {
			return b
		}
	}
	return nil
}

// trigger finds a trigger of the block by ID or slug; an empty name selects the
// only trigger.
func (b *Block) trigger(name string) (*Trigger, error) {
	if name == "" {
		if len(b.Triggers) == 1 {
			for _, t := range b.Triggers {
				return t, nil
			}
		}
		return nil, fmt.Errorf("%s has %d triggers; name one in action", b.label(), len(b.Triggers))
	}
	if t := b.Triggers[name]; t != nil {
		return t, nil
	}
	for _, t := range b.Triggers {
		if t.Slug == name {
			return t, nil
		}
	}
	return nil, fmt.Errorf("%s has no trigger %q", b.label(), name)
}

// label names a step in errors: its slug, else its ID.
func (s *Step) label() string {
	if s.Slug != "" {
		return s.Slug
	}
	return s.ID
}

func (b *Block) label() string {
	if b.Slug != "" {
		return "logic block " + b.Slug
	}
	return "logic block " + b.ID
}

// link finds the link of a port to a target named by ID or slug.
func (b *Block) link(port, target string) (Link, error) { return b.linkByID(port, "", target) }

// linkByID is link for a step.call that also names its target by node ID
// (targetId): the ID decides when set, and target only names it in errors.
func (b *Block) linkByID(port, targetID, target string) (Link, error) {
	// The rule is shared with the edit-time check in kinds (M6).
	candidates := make([]calllink.Link, len(b.Links))
	for i, l := range b.Links {
		candidates[i] = calllink.Link{Port: l.Port, Target: l.Target, Slug: l.Slug}
	}
	target = cmp.Or(target, targetID)
	var found []Link
	for _, i := range calllink.Resolve(candidates, port, targetID, target) {
		found = append(found, b.Links[i])
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		if target == "" {
			return Link{}, fmt.Errorf("%s has no edge to call; connect it to a block first", b.label())
		}
		return Link{}, fmt.Errorf("%s has no edge to %q; connect them to allow the call", b.label(), target)
	}
	return Link{}, fmt.Errorf("%s has several edges that match; set target", b.label())
}
