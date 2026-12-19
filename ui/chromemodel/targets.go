package chromemodel

import (
	"cmp"
	"encoding/json"
)

// Targets retains ownership across deletions so historical entries can still
// highlight a surviving parent block, and the last display name of every
// block it saw, so a removed block can still be named. It is local to one
// project.
type Targets struct{ owners, parents, names map[string]string }

func (t *Targets) init() {
	if t.owners == nil {
		t.owners = map[string]string{}
		t.parents = map[string]string{}
		t.names = map[string]string{}
	}
}

// Name is the last display name (or slug) a snapshot gave the block, or "".
func (t *Targets) Name(id string) string { return t.names[id] }
func (t *Targets) Snapshot(body []byte) error {
	var s struct {
		Nodes []struct{ ID, Parent, Slug, DisplayName string }
		Edges []struct{ ID, From string }
		Notes map[string][]struct{ ID string }
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return err
	}
	t.init()
	for _, n := range s.Nodes {
		t.parents[n.ID] = n.Parent
		if name := cmp.Or(n.DisplayName, n.Slug); name != "" {
			t.names[n.ID] = name
		}
	}
	for _, e := range s.Edges {
		t.owners[e.ID] = e.From
	}
	for node, notes := range s.Notes {
		for _, n := range notes {
			t.owners[n.ID] = node
		}
	}
	return nil
}
func (t *Targets) Observe(e Entry) {
	t.init()
	if e.Type == "note.add" || e.Type == "edge.connect" {
		if id := e.BlockID(); id != "" {
			t.owners[e.Target] = id
		}
	}
	if e.Type == "node.add" {
		var a struct{ Parent string }
		if json.Unmarshal(e.Args, &a) == nil {
			t.parents[e.Target] = a.Parent
		}
	}
}
func (t *Targets) Block(e Entry) string {
	t.Observe(e)
	id := e.BlockID()
	if id == "" {
		id = t.owners[e.Target]
	}
	// Owners can themselves be child nodes. Bound traversal even for an
	// untrusted snapshot containing a parent cycle.
	for steps := 0; steps < len(t.parents)+len(t.owners)+1; steps++ {
		if next := t.owners[id]; next != "" {
			id = next
			continue
		}
		if parent := t.parents[id]; parent != "" {
			id = parent
			continue
		}
		return id
	}
	return ""
}
