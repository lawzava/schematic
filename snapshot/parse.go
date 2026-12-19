package snapshot

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lawzava/schematic/model"
	"go.yaml.in/yaml/v3"
)

// Parsed is a checked snapshot: the generation it came from and the model it
// holds, nodes and edges sorted by ID.
type Parsed struct {
	Generation Meta
	Model      model.Snapshot
	Layout     []model.Layout
}

// ErrPartialEdit marks a tree that is not exactly what Export wrote.
var ErrPartialEdit = errors.New("snapshot: partial edits are not supported (decision #22); restore an unedited snapshot")

// Parse reads a whole tree and checks it: every file listed in
// generation.yaml is present with its digest and no other file is, and the
// semantic hash of the parsed model equals generation.yaml's. Any edit,
// deletion or addition fails with a message that names the file.
func Parse(t Tree) (*Parsed, error) {
	genPath := Root + "/" + generationFile
	raw, ok := t[genPath]
	if !ok {
		return nil, fmt.Errorf("%w: %s is missing", ErrPartialEdit, genPath)
	}
	meta, files, err := parseGeneration(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrPartialEdit, genPath, err)
	}
	// Threat model: the digests catch accidental edits and name the file. They
	// are not a signature: whoever rewrites a digest in generation.yaml as
	// well can change only what the semantic hash below does not cover, which
	// is layout and comments, never what the system runs. A restore from a
	// commit is protected by git's object hashes.
	var problems []string
	for _, p := range sortedKeys(t) {
		if p == genPath {
			continue
		}
		rel, ok := strings.CutPrefix(p, Root+"/")
		want, listed := files[rel]
		switch {
		case !ok || !listed:
			problems = append(problems, p+" is not part of the snapshot")
		case Digest(t[p]) != want:
			problems = append(problems, p+" was edited")
		}
	}
	for _, rel := range sortedKeys(files) {
		if _, ok := t[Root+"/"+rel]; !ok {
			problems = append(problems, Root+"/"+rel+" is missing")
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrPartialEdit, strings.Join(problems, "; "))
	}

	r := reader{tree: t, used: map[string]bool{genPath: true}, paths: map[string]string{}}
	for _, p := range sortedKeys(t) {
		rel := strings.TrimPrefix(p, Root+"/")
		dir, name := path.Split(rel)
		if dir != blocksDir+"/" || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		r.used[p] = true
		if err := r.block(p, strings.TrimSuffix(name, ".yaml")); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrPartialEdit, p, err)
		}
	}
	for _, pe := range r.pending {
		from, ok1 := r.paths[pe.from]
		to, ok2 := r.paths[pe.to]
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("%w: %s: edge %s names a node that does not exist", ErrPartialEdit, pe.file, pe.edge.ID)
		}
		if top, _, _ := strings.Cut(pe.from, "/"); Root+"/"+blocksDir+"/"+top+".yaml" != pe.file {
			return nil, fmt.Errorf("%w: %s: edge %s leaves another block", ErrPartialEdit, pe.file, pe.edge.ID)
		}
		pe.edge.FromNode, pe.edge.ToNode = from, to
		r.edges = append(r.edges, pe.edge)
	}
	over := Root + "/" + overridesFile
	r.used[over] = true
	if err := r.overrides(over); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrPartialEdit, over, err)
	}
	var layout []model.Layout
	if p := Root + "/" + layoutFile; t[p] != nil {
		r.used[p] = true
		if layout, err = r.layout(p); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrPartialEdit, p, err)
		}
	}
	for _, p := range sortedKeys(t) {
		if !r.used[p] {
			return nil, fmt.Errorf("%w: %s is not part of the snapshot", ErrPartialEdit, p)
		}
	}
	if hash := hashOf(r.nodes, r.edges); hash != meta.SemanticHash {
		return nil, fmt.Errorf("%w: the semantic hash of the files is %s, generation.yaml says %s", ErrPartialEdit, hash, meta.SemanticHash)
	}
	snap := model.Snapshot{Nodes: r.nodes, Edges: r.edges}
	slices.SortFunc(snap.Nodes, func(a, b model.Node) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(snap.Edges, func(a, b model.Edge) int { return cmp.Compare(a.ID, b.ID) })
	if snap.Nodes == nil {
		snap.Nodes = []model.Node{}
	}
	if snap.Edges == nil {
		snap.Edges = []model.Edge{}
	}
	return &Parsed{Generation: meta, Model: snap, Layout: layout}, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func parseGeneration(raw []byte) (Meta, map[string]string, error) {
	var m Meta
	files := map[string]string{}
	top, err := decodeYAML(raw)
	if err != nil {
		return m, nil, err
	}
	var f int64
	err = eachPair(top, func(k string, v *yaml.Node) error {
		var err error
		switch k {
		case "format":
			f, err = integer(v)
		case "env":
			m.Env, err = text(v)
		case "seq":
			m.Seq, err = integer(v)
		case "revision":
			m.Revision, err = integer(v)
		case "semanticHash":
			m.SemanticHash, err = text(v)
		case "stackVersion":
			m.StackVersion, err = text(v)
		case "files":
			err = eachPair(v, func(p string, d *yaml.Node) error {
				s, err := text(d)
				files[p] = s
				return err
			})
		default:
			err = fmt.Errorf("unknown field %q", k)
		}
		return err
	})
	if err != nil {
		return m, nil, err
	}
	if f != format {
		return m, nil, fmt.Errorf("format %d is not supported (want %d)", f, format)
	}
	if m.Env != "draft" && m.Env != "prod" || m.SemanticHash == "" {
		return m, nil, fmt.Errorf("env and semanticHash are required")
	}
	return m, files, nil
}

// pendingEdge is an edge whose ends are resolved once every node is known.
type pendingEdge struct {
	file, from, to string
	edge           model.Edge
}

type reader struct {
	tree    Tree
	used    map[string]bool
	paths   map[string]string // slug path to node ID
	ids     map[string]bool
	nodes   []model.Node
	edges   []model.Edge
	pending []pendingEdge
}

func (r *reader) block(file, slug string) error {
	top, err := decodeYAML(r.tree[file])
	if err != nil {
		return err
	}
	return r.node(file, top, "", "", slug)
}

// node reads one node mapping. want is the slug the file name or nesting
// requires; prefix is the parent's slug path.
func (r *reader) node(file string, m *yaml.Node, parent, prefix, want string) error {
	var n model.Node
	var cfg any
	var sourceFile string
	var hasConfig, hasVersion bool
	var kids, edges *yaml.Node
	err := eachPair(m, func(k string, v *yaml.Node) error {
		var err error
		switch k {
		case "kind":
			n.Kind, err = text(v)
		case "kindVersion":
			var kv int64
			kv, err = integer(v)
			n.KindVersion, hasVersion = int(kv), true
		case "id":
			n.ID, err = text(v)
		case "slug":
			n.Slug, err = text(v)
		case "displayName":
			n.DisplayName, err = text(v)
		case "intent":
			n.Intent, err = text(v)
		case "config":
			cfg, err = fromYAML(v)
			hasConfig = true
		case "sourceFile":
			sourceFile, err = text(v)
		case "nodes":
			kids = v
		case "edges":
			if parent != "" {
				return fmt.Errorf("line %d: edges belong to the block", v.Line)
			}
			edges = v
		default:
			err = fmt.Errorf("line %d: unknown field %q", v.Line, k)
		}
		return err
	})
	if err != nil {
		return err
	}
	if n.Kind == "" || n.ID == "" || !hasConfig || !hasVersion {
		return fmt.Errorf("line %d: a node needs kind, kindVersion, id and config", m.Line)
	}
	if n.Slug != want && want != "" || !validSlug(n.Slug) {
		return fmt.Errorf("line %d: slug %q does not match its place %q", m.Line, n.Slug, want)
	}
	obj, ok := cfg.(map[string]any)
	if !ok {
		return fmt.Errorf("line %d: config must be a mapping", m.Line)
	}
	p := path.Join(prefix, n.Slug)
	if _, dup := r.paths[p]; dup {
		return fmt.Errorf("line %d: two nodes are named %s", m.Line, p)
	}
	if r.ids == nil {
		r.ids = map[string]bool{}
	}
	if r.ids[n.ID] {
		return fmt.Errorf("line %d: id %s appears twice", m.Line, n.ID)
	}
	r.ids[n.ID] = true
	r.paths[p] = n.ID
	if sourceFile != "" {
		if sourceFile != p+".go" {
			return fmt.Errorf("line %d: sourceFile must be %s.go", m.Line, p)
		}
		if _, has := obj["source"]; has {
			return fmt.Errorf("line %d: a code node has its source in a file, not in config", m.Line)
		}
		src := Root + "/" + blocksDir + "/" + sourceFile
		b, ok := r.tree[src]
		if !ok {
			return fmt.Errorf("%s is missing", src)
		}
		r.used[src] = true
		obj["source"] = string(b)
	}
	raw, err := encodeJSON(obj)
	if err != nil {
		return err
	}
	n.ParentID, n.Config = parent, json.RawMessage(raw)
	r.nodes = append(r.nodes, n)
	if kids != nil {
		if kids.Kind != yaml.SequenceNode {
			return fmt.Errorf("line %d: nodes must be a list", kids.Line)
		}
		for _, k := range kids.Content {
			slug := ""
			if k.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(k.Content); i += 2 {
					if k.Content[i].Value == "slug" {
						slug = k.Content[i+1].Value
					}
				}
			}
			if slug == "" {
				return fmt.Errorf("line %d: a node needs a slug", k.Line)
			}
			if err := r.node(file, k, n.ID, p, slug); err != nil {
				return err
			}
		}
	}
	if edges != nil {
		if edges.Kind != yaml.SequenceNode {
			return fmt.Errorf("line %d: edges must be a list", edges.Line)
		}
		for _, e := range edges.Content {
			if err := r.edge(file, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *reader) edge(file string, m *yaml.Node) error {
	var pe pendingEdge
	pe.file = file
	var cfg any
	var hasConfig bool
	err := eachPair(m, func(k string, v *yaml.Node) error {
		var err error
		switch k {
		case "id":
			pe.edge.ID, err = text(v)
		case "from":
			pe.from, err = text(v)
		case "fromPort":
			pe.edge.FromPort, err = text(v)
		case "to":
			pe.to, err = text(v)
		case "toPort":
			pe.edge.ToPort, err = text(v)
		case "config":
			cfg, err = fromYAML(v)
			hasConfig = true
		default:
			err = fmt.Errorf("line %d: unknown field %q", v.Line, k)
		}
		return err
	})
	if err != nil {
		return err
	}
	if pe.edge.ID == "" || pe.from == "" || pe.to == "" || !hasConfig {
		return fmt.Errorf("line %d: an edge needs id, from, to and config", m.Line)
	}
	if r.ids[pe.edge.ID] {
		return fmt.Errorf("line %d: id %s appears twice", m.Line, pe.edge.ID)
	}
	r.ids[pe.edge.ID] = true
	if _, ok := cfg.(map[string]any); !ok {
		return fmt.Errorf("line %d: config must be a mapping", m.Line)
	}
	raw, err := encodeJSON(cfg)
	if err != nil {
		return err
	}
	pe.edge.Config = json.RawMessage(raw)
	r.pending = append(r.pending, pe)
	return nil
}

func (r *reader) overrides(file string) error {
	b, ok := r.tree[file]
	if !ok {
		return fmt.Errorf("missing")
	}
	top, err := decodeYAML(b)
	if err != nil {
		return err
	}
	return eachPair(top, func(k string, v *yaml.Node) error {
		if k != "overrides" || v.Kind != yaml.SequenceNode || len(v.Content) > 0 {
			return fmt.Errorf("line %d: restoring overrides is not supported", v.Line)
		}
		return nil
	})
}

func (r *reader) layout(file string) ([]model.Layout, error) {
	top, err := decodeYAML(r.tree[file])
	if err != nil {
		return nil, err
	}
	var out []model.Layout
	err = eachPair(top, func(k string, v *yaml.Node) error {
		if k != "layout" || v.Kind != yaml.SequenceNode {
			return fmt.Errorf("line %d: want a layout list", v.Line)
		}
		for _, item := range v.Content {
			var l model.Layout
			var node string
			err := eachPair(item, func(k string, v *yaml.Node) error {
				var err error
				switch k {
				case "node":
					node, err = text(v)
				case "x":
					l.X, err = number(v)
				case "y":
					l.Y, err = number(v)
				case "w":
					l.W, err = number(v)
				case "h":
					l.H, err = number(v)
				case "collapsed":
					l.Collapsed, err = boolean(v)
				default:
					err = fmt.Errorf("line %d: unknown field %q", v.Line, k)
				}
				return err
			})
			if err != nil {
				return err
			}
			id, ok := r.paths[node]
			if !ok {
				return fmt.Errorf("line %d: no node %q", item.Line, node)
			}
			l.NodeID = id
			out = append(out, l)
		}
		return nil
	})
	return out, err
}

// ReadDir reads the snapshot under dir: dir holds the .schematic directory (a
// history worktree or a copy of it), or is that directory. Only the snapshot
// files are read; anything that is not a regular file is an error.
func ReadDir(dir string) (Tree, error) {
	root := filepath.Join(dir, Root)
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		if _, err := os.Stat(filepath.Join(dir, generationFile)); err != nil {
			return nil, fmt.Errorf("snapshot: %s holds no %s directory", dir, Root)
		}
		root = dir
	}
	t := Tree{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := Root + "/" + filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			return fmt.Errorf("%w: %s is not a regular file", ErrPartialEdit, name)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		t[name] = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}
