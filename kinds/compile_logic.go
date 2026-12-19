package kinds

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

// compileLogicGraph emits a logic block's access policies and its graph
// resource. The graph resource carries the block-wide defaults of decision #15
// (retries and timeout) and the links a step.call may use: the blocks this
// logic block has a data-api or call edge to. The edge is the permission, so a
// target that is not listed here is unreachable for the executor.
func compileLogicGraph(n model.Node, m ModelView) ([]compile.Resource, error) {
	out, err := compileAccess(n, m)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Retries        int `json:"retries"`
		TimeoutSeconds int `json:"timeoutSeconds"`
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	type link struct {
		Edge   string `json:"edge"`
		Port   string `json:"port"`
		Target string `json:"target"`
		Slug   string `json:"slug"`
		Kind   string `json:"kind"`
	}
	links := []link{}
	for _, e := range m.Edges() {
		if e.FromNode != n.ID {
			continue
		}
		var port, kind string
		switch {
		case e.FromPort == "data-api" && e.ToPort == "data-api":
			port, kind = "data-api", "data"
		case e.FromPort == "call" && e.ToPort == "invoke":
			port, kind = "call", "logic"
		case e.FromPort == "outbound" && e.ToPort == "outbound":
			// The edge to an integration block: the permission for email and
			// HTTP, which leave only through runtime/egress (M4.5).
			port, kind = "outbound", "integration"
		default:
			continue
		}
		target, ok := m.Node(e.ToNode)
		if !ok || target.Kind != kind {
			return nil, fmt.Errorf("A %s edge must end at a %s block.", port, kind)
		}
		links = append(links, link{Edge: e.ID, Port: port, Target: target.ID, Slug: target.Slug, Kind: kind})
	}
	slices.SortFunc(links, func(a, b link) int { return cmp.Compare(a.Edge, b.Edge) })
	graph, err := makeResource(n.ID, "graph", "logic.graph", map[string]any{
		"logic": n.ID, "slug": n.Slug, "retries": cfg.Retries, "timeoutSeconds": cfg.TimeoutSeconds, "links": links,
	})
	if err != nil {
		return nil, err
	}
	return append(out, graph), nil
}

// compileStep emits one resource per flow step. From lists the nodes and ports
// whose output feeds this step (the targets of its in-port edges), so the
// executor rebuilds the graph from the steps alone.
func compileStep(n model.Node, m ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	parent, ok := m.Node(n.ParentID)
	if !ok || parent.Kind != "logic" {
		return nil, fmt.Errorf("A step needs a logic parent.")
	}
	type ref struct {
		Node string `json:"node"`
		Port string `json:"port"`
	}
	from := []ref{}
	for _, e := range m.Edges() {
		if e.FromNode == n.ID && e.FromPort == "in" {
			from = append(from, ref{Node: e.ToNode, Port: e.ToPort})
		}
	}
	slices.SortFunc(from, func(a, b ref) int {
		if c := cmp.Compare(a.Node, b.Node); c != 0 {
			return c
		}
		return cmp.Compare(a.Port, b.Port)
	})
	config := json.RawMessage(n.Config)
	if n.Kind == "step.call" {
		// The runtime calls the block that targetId names, under the
		// name it has now (call_target.go).
		config = currentCallConfig(config, m)
	}
	r, err := makeResource(parent.ID, "step."+n.ID, "logic.step", map[string]any{
		"logic": parent.ID, "node": n.ID, "slug": n.Slug, "kind": n.Kind, "config": config, "from": from,
	})
	if err != nil {
		return nil, err
	}
	return []compile.Resource{r}, nil
}

func compileEvent(n model.Node, m ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg struct{ Event, Source string }
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	parent, ok := m.Node(n.ParentID)
	if !ok || parent.Kind != "logic" {
		return nil, fmt.Errorf("Event trigger needs a logic parent.")
	}
	r, err := makeResource(parent.ID, "event."+n.ID, "event.trigger", map[string]any{
		"logic": parent.ID, "trigger": n.ID, "slug": n.Slug, "event": cfg.Event, "source": cfg.Source,
	})
	if err != nil {
		return nil, err
	}
	return []compile.Resource{r}, nil
}
