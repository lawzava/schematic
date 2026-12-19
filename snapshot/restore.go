package snapshot

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/lawzava/schematic/model"
)

// Actor is who a restore is recorded as.
var Actor = model.Actor{Type: model.ActorSystem, ID: "restore"}

// Result describes a restore.
type Result struct {
	// Generation is the generation the snapshot was taken from.
	Generation Meta
	// Revision is the project's head revision after the restore.
	Revision int64
	// Hash is the semantic hash of the restored model; it equals the
	// generation's.
	Hash string
	// ChangeID is empty when the model already was the snapshot's.
	ChangeID string
}

// Restore replaces the project's model with the snapshot in t, for disaster
// recovery (decision #22). It parses and checks the whole tree first (see
// Parse). It then replaces the model by difference, as one change by the
// system actor: a node that keeps its ID, kind and parent is updated in place
// (never removed), so its notes and layout stay; other nodes and edges are
// removed or added with the snapshot's IDs. The store validates every node
// and edge of the result against the complete graph and commits only when the
// result has the generation's semantic hash. Ink and app data are not part of
// a snapshot; field provenance of what the restore writes is default.
func Restore(ctx context.Context, store *model.Store, project string, t Tree) (Result, error) {
	p, err := Parse(t)
	if err != nil {
		return Result{}, err
	}
	cur, err := store.Snapshot(ctx, project)
	if err != nil {
		return Result{}, err
	}
	ops, err := replaceOps(cur, p)
	if err != nil {
		return Result{}, err
	}
	res := Result{Generation: p.Generation, Hash: p.Generation.SemanticHash, Revision: cur.Revision}
	if len(ops) == 0 {
		return res, nil
	}
	// Every restore is its own change, never a replay of an earlier one.
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return Result{}, err
	}
	applied, err := store.ApplyReplacement(ctx, model.Change{
		ProjectID: project, BaseRevision: cur.Revision, Actor: Actor,
		IdempotencyKey: fmt.Sprintf("restore:%d:%s:%s", cur.Revision, p.Generation.SemanticHash, hex.EncodeToString(nonce)),
		Rationale:      fmt.Sprintf("Restored %s generation %d from its text snapshot.", p.Generation.Env, p.Generation.Seq),
		Ops:            ops,
	}, p.Generation.SemanticHash)
	if err != nil {
		return Result{}, fmt.Errorf("snapshot: restore: %w", err)
	}
	res.Revision, res.ChangeID = applied.Revision, applied.ChangeID
	return res, nil
}

// replaceOps returns the operations that turn cur into the snapshot's model.
func replaceOps(cur *model.Snapshot, p *Parsed) ([]model.Op, error) {
	want, err := newGraph(p.Model.Nodes)
	if err != nil {
		return nil, err
	}
	have := map[string]model.Node{}
	for _, n := range cur.Nodes {
		have[n.ID] = n
	}
	// A node is kept when it has the same ID, kind and parent and its parent
	// is kept. A kept node is updated in place, whatever its config.
	kept := map[string]bool{}
	var keep func(id string) bool
	keep = func(id string) bool {
		if v, ok := kept[id]; ok {
			return v
		}
		c, inCur := have[id]
		w, inWant := want.byID[id]
		ok := inCur && inWant && c.Kind == w.Kind && c.KindVersion == w.KindVersion && c.ParentID == w.ParentID &&
			(c.ParentID == "" || keep(c.ParentID))
		kept[id] = ok
		return ok
	}
	for _, n := range cur.Nodes {
		keep(n.ID)
	}
	wantEdges := map[string]model.Edge{}
	for _, e := range p.Model.Edges {
		wantEdges[e.ID] = e
	}
	var ops []model.Op
	// Edges between kept nodes that the snapshot lacks or changes go; the
	// edges of removed nodes go with them. Edges hold no notes, so a changed
	// one is disconnected and connected again.
	keptEdge := map[string]bool{}
	for _, e := range cur.Edges {
		if !kept[e.FromNode] || !kept[e.ToNode] {
			continue
		}
		w, ok := wantEdges[e.ID]
		if ok && w.FromNode == e.FromNode && w.FromPort == e.FromPort && w.ToNode == e.ToNode && w.ToPort == e.ToPort && sameConfig(e.Config, w.Config) {
			keptEdge[e.ID] = true
			continue
		}
		ops = append(ops, model.EdgeDisconnect{ID: e.ID})
	}
	for _, n := range cur.Nodes {
		if !kept[n.ID] && (n.ParentID == "" || kept[n.ParentID]) {
			ops = append(ops, model.NodeRemove{ID: n.ID})
		}
	}
	// Kept nodes whose slug changes step aside first, so slugs can swap. A
	// temporary slug is one no node uses now or after the restore.
	taken := map[string]bool{}
	for _, n := range cur.Nodes {
		taken[n.Slug] = true
	}
	for _, n := range p.Model.Nodes {
		taken[n.Slug] = true
	}
	next := 0
	moved := map[string]bool{}
	for _, n := range cur.Nodes {
		if kept[n.ID] && n.Slug != want.byID[n.ID].Slug {
			tmp := ""
			for tmp == "" || taken[tmp] {
				next++
				tmp = fmt.Sprintf("restore-%d", next)
			}
			taken[tmp] = true
			ops = append(ops, model.NodeRename{ID: n.ID, Slug: tmp})
			moved[n.ID] = true
		}
	}
	var walk func(parent string)
	walk = func(parent string) {
		for _, w := range want.children[parent] {
			if kept[w.ID] {
				c := have[w.ID]
				if moved[w.ID] || c.DisplayName != w.DisplayName {
					ops = append(ops, model.NodeRename{ID: w.ID, Slug: w.Slug, DisplayName: w.DisplayName})
				}
				if !sameConfig(c.Config, w.Config) {
					ops = append(ops, model.NodeReplaceConfig{ID: w.ID, Config: w.Config})
				}
				if c.Intent != w.Intent {
					ops = append(ops, model.NodeSetIntent{ID: w.ID, Text: w.Intent})
				}
			} else {
				ops = append(ops, model.NodeAdd{ID: w.ID, Kind: w.Kind, KindVersion: w.KindVersion, Parent: w.ParentID, Slug: w.Slug, DisplayName: w.DisplayName, Config: w.Config})
				if w.Intent != "" {
					ops = append(ops, model.NodeSetIntent{ID: w.ID, Text: w.Intent})
				}
			}
			walk(w.ID)
		}
	}
	walk("")
	edges := slices.Clone(p.Model.Edges)
	slices.SortFunc(edges, func(a, b model.Edge) int { return cmp.Compare(a.ID, b.ID) })
	for _, e := range edges {
		if !keptEdge[e.ID] {
			ops = append(ops, model.EdgeConnect{ID: e.ID, From: e.FromNode, FromPort: e.FromPort, To: e.ToNode, ToPort: e.ToPort, Config: e.Config})
		}
	}
	for _, l := range p.Layout {
		ops = append(ops, model.LayoutSet{NodeID: l.NodeID, X: l.X, Y: l.Y, W: l.W, H: l.H, Collapsed: l.Collapsed})
	}
	return ops, nil
}

// sameConfig compares two configs in canonical form.
func sameConfig(a, b []byte) bool {
	x, err1 := decodeJSON(a)
	y, err2 := decodeJSON(b)
	if err1 != nil || err2 != nil {
		return false
	}
	xb, err1 := encodeJSON(x)
	yb, err2 := encodeJSON(y)
	return err1 == nil && err2 == nil && bytes.Equal(xb, yb)
}
