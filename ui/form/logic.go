package form

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

// Editor limits the sheet to the canvas selection or one direct logic child.
func (m Model) Editor(root, id string) (Block, bool) {
	p, ok := m.Nodes[root]
	if !ok || root == "" || p.Parent != "" {
		return Block{}, false
	}
	if id == root {
		return p, true
	}
	b, ok := m.Nodes[id]
	if !ok || p.Kind != "logic" || b.Parent != root ||
		!(strings.HasPrefix(b.Kind, "trigger.") || strings.HasPrefix(b.Kind, "step.")) {
		return Block{}, false
	}
	return b, true
}

// LogicChild contains only what affects the parent's list, not the whole config.
type LogicChild struct {
	ID, Kind, Label, Slug, Route string
}

// LogicChildren groups steps by trigger, following flow edges from provider
// to consumer. Shared steps appear once; disconnected steps follow the groups.
// Slugs break ties for navigation, not execution.
func (m Model) LogicChildren(root string) []LogicChild {
	if p, ok := m.Editor(root, root); !ok || p.Kind != "logic" {
		return nil
	}
	var triggers, steps []string
	next := map[string][]string{}
	for id, b := range m.Nodes {
		if b.Parent != root {
			continue
		}
		if _, ok := m.Editor(root, id); !ok {
			continue
		}
		if strings.HasPrefix(b.Kind, "trigger.") {
			triggers = append(triggers, id)
		} else {
			steps = append(steps, id)
		}
	}
	for _, e := range m.Edges {
		if e.FromPort == "in" && m.Nodes[e.From].Parent == root && m.Nodes[e.To].Parent == root {
			next[e.To] = append(next[e.To], e.From)
		}
	}
	compare := func(a, b string) int {
		return cmp.Or(cmp.Compare(m.Nodes[a].Slug, m.Nodes[b].Slug), cmp.Compare(a, b))
	}
	var rows []LogicChild
	seen := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		b, ok := m.Editor(root, id)
		if !ok || seen[id] {
			return
		}
		seen[id] = true
		c := LogicChild{ID: id, Kind: b.Kind, Label: cmp.Or(b.DisplayName, b.Slug, id), Slug: b.Slug}
		if b.Kind == "trigger.http" {
			cfg := struct{ Method, Path string }{"GET", "/"}
			if json.Unmarshal(b.Config, &cfg) == nil {
				c.Route = cfg.Method + " " + cfg.Path
			}
		}
		rows = append(rows, c)
		slices.SortFunc(next[id], compare)
		for _, child := range next[id] {
			visit(child)
		}
	}
	for _, group := range [][]string{triggers, steps} {
		slices.SortFunc(group, compare)
		for _, id := range group {
			visit(id)
		}
	}
	return rows
}
