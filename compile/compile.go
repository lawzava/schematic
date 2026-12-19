package compile

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Compile returns the desired graph, or an empty graph and sorted problems.
// A resource that a block cannot emit yet (it is still being edited) and every
// resource that depends on it are left out of the graph and listed in
// ResourceGraph.Incomplete instead; the caller keeps what they deployed before
// rather than pruning it.
func Compile(m Snapshot, s Stack, env EnvView) (ResourceGraph, []Problem) {
	var problems []Problem
	add := func(id, p, message string) { problems = append(problems, Problem{id, p, message}) }
	if m.Registry == nil {
		add("", "", "Kind registry is not configured.")
	}
	def, known := lookupStack(s.Version)
	if !known {
		add("", "/stack/version", unsupportedStack(s.Version))
	}
	if env.Name != "draft" && env.Name != "prod" {
		add("", "/environment", "Environment must be draft or prod.")
	}
	// The pinned stack defines the defaults; explicit settings win.
	if s.Settings.DraftPathPrefix == "" {
		s.Settings.DraftPathPrefix = cmp.Or(def.DraftPathPrefix, "/draft")
	}
	if s.Settings.ProdPathPrefix == "" {
		s.Settings.ProdPathPrefix = cmp.Or(def.ProdPathPrefix, "/prod")
	}
	for _, prefix := range []string{s.Settings.DraftPathPrefix, s.Settings.ProdPathPrefix} {
		if !validPath(prefix) || prefix == "/" {
			add("", "/stack/settings", "Route prefixes must be clean absolute paths other than /.")
		}
	}
	if s.Settings.DraftPathPrefix == s.Settings.ProdPathPrefix || strings.HasPrefix(s.Settings.DraftPathPrefix, s.Settings.ProdPathPrefix+"/") || strings.HasPrefix(s.Settings.ProdPathPrefix, s.Settings.DraftPathPrefix+"/") {
		add("", "/stack/settings", "Draft and prod route prefixes must not overlap.")
	}
	view := snapshotView{nodes: make(map[string]Node), edges: slices.Clone(m.Edges)}
	nodes := slices.Clone(m.Nodes)
	slices.SortFunc(nodes, func(a, b Node) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(view.edges, func(a, b Edge) int { return cmp.Compare(a.ID, b.ID) })
	for _, n := range nodes {
		if !validID(n.ID) {
			add(n.ID, "/id", "Node ID must be non-empty and contain no slash.")
		}
		if _, exists := view.nodes[n.ID]; exists {
			add(n.ID, "/id", "Duplicate node ID.")
		}
		view.nodes[n.ID] = n
	}
	seenEdges := make(map[string]bool)
	for _, e := range view.edges {
		if !validID(e.ID) || seenEdges[e.ID] {
			add(e.FromNode, "/edges", "Edge IDs must be non-empty, unique, and contain no slash.")
		}
		seenEdges[e.ID] = true
		if _, ok := view.nodes[e.FromNode]; !ok {
			add(e.FromNode, "/edges/"+e.ID, "Edge source does not exist.")
		}
		if _, ok := view.nodes[e.ToNode]; !ok {
			add(e.FromNode, "/edges/"+e.ID, "Edge destination does not exist.")
		}
	}
	if len(problems) != 0 {
		return failed(problems)
	}
	graph := ResourceGraph{ProjectID: m.ProjectID, Environment: env.Name, StackVersion: s.Version, Resources: []Resource{}, Edges: []Dependency{}}
	for _, n := range nodes {
		resources, err := m.Registry.CompileNode(n, view, s, env)
		if err != nil {
			add(n.ID, "", err.Error())
			continue
		}
		graph.Resources = append(graph.Resources, resources...)
	}
	// L2 is computed. The model currently exposes no persisted overrides.
	// When it does, apply (nodeID, resourceKey, path) overrides here, before
	// canonicalization; missing keys/paths must report orphan problems.
	slices.SortFunc(graph.Resources, func(a, b Resource) int { return cmp.Compare(a.Key, b.Key) })
	keys := make(map[string]bool)
	incomplete := make(map[string]*Incomplete)
	for i := range graph.Resources {
		r := &graph.Resources[i]
		name, ok := strings.CutPrefix(r.Key, r.Owner+"/")
		if _, ownerExists := view.nodes[r.Owner]; !ownerExists || !ok || !validID(name) || r.Kind == "" || keys[r.Key] {
			add(r.Owner, "", "Invalid or duplicate resource key or owner: "+r.Key)
		}
		keys[r.Key] = true
		if r.Incomplete != "" {
			incomplete[r.Key] = &Incomplete{Key: r.Key, Kind: r.Kind, Owner: r.Owner, Message: r.Incomplete, Safety: r.Safety}
			continue
		}
		var err error
		r.Spec, err = canonical(r.Spec)
		if err != nil {
			add(r.Owner, "", "Invalid resource spec: "+r.Key)
		}
	}
	waitFor(graph.Resources, incomplete, view)
	complete := graph.Resources[:0]
	for _, r := range graph.Resources {
		if inc := incomplete[r.Key]; inc != nil {
			graph.Incomplete = append(graph.Incomplete, *inc)
			continue
		}
		complete = append(complete, r)
	}
	graph.Resources = complete
	for i := range graph.Resources {
		r := &graph.Resources[i]
		for _, dep := range r.DependsOn {
			if !keys[dep] || dep == r.Key {
				add(r.Owner, "", "Invalid resource dependency: "+dep)
			}
			graph.Edges = append(graph.Edges, Dependency{r.Key, dep})
		}
		r.DependsOn = nil
	}
	slices.SortFunc(graph.Edges, func(a, b Dependency) int {
		if c := cmp.Compare(a.From, b.From); c != 0 {
			return c
		}
		return cmp.Compare(a.To, b.To)
	})
	graph.Edges = slices.Compact(graph.Edges)
	if len(problems) != 0 {
		return failed(problems)
	}
	return graph, nil
}

// waitFor marks every resource that depends on an incomplete one, directly or
// through others, as waiting for it. resources are sorted by key and each
// resource's dependencies are tried in sorted order, so the choice of what a
// resource waits for is deterministic.
func waitFor(resources []Resource, incomplete map[string]*Incomplete, view snapshotView) {
	for changed := len(incomplete) > 0; changed; {
		changed = false
		for _, r := range resources {
			if incomplete[r.Key] != nil {
				continue
			}
			deps := slices.Clone(r.DependsOn)
			slices.Sort(deps)
			for _, dep := range deps {
				w := incomplete[dep]
				if w == nil {
					continue
				}
				root := incomplete[cmp.Or(w.WaitsFor, w.Key)]
				msg := root.Message
				if root.Owner != r.Owner {
					block := root.Owner
					if n, ok := view.nodes[root.Owner]; ok && n.Slug != "" {
						block = n.Slug
					}
					msg = fmt.Sprintf("Waits for block %q: %s", block, root.Message)
				}
				incomplete[r.Key] = &Incomplete{Key: r.Key, Kind: r.Kind, Owner: r.Owner, Message: msg, WaitsFor: root.Key, Safety: r.Safety}
				changed = true
				break
			}
		}
	}
}

func failed(problems []Problem) (ResourceGraph, []Problem) {
	slices.SortFunc(problems, func(a, b Problem) int {
		if c := cmp.Compare(a.NodeID, b.NodeID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return ResourceGraph{}, problems
}

func canonical(raw json.RawMessage) (json.RawMessage, error) {
	if !json.Valid(raw) {
		return nil, fmt.Errorf("invalid JSON")
	}
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value) // encoding/json sorts object keys recursively.
}

func validID(id string) bool { return id != "" && !strings.Contains(id, "/") }
func validPath(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.ContainsAny(p, "?#\\")
}

type snapshotView struct {
	nodes map[string]Node
	edges []Edge
}

func (v snapshotView) Node(id string) (Node, bool) {
	n, ok := v.nodes[id]
	n.Config = slices.Clone(n.Config)
	return n, ok
}

func (v snapshotView) Edges() []Edge {
	out := slices.Clone(v.edges)
	for i := range out {
		out[i].Config = slices.Clone(out[i].Config)
	}
	return out
}
