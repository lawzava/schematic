package main

import (
	"slices"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

// toCompileSnapshot is the one converter from the model to the compiler's
// input (compile never imports model). It copies the semantic fields only:
// display names, intent and layout are presentational and never reach the
// compiler. Config bytes are cloned, so the compiler cannot alias the store's.
func toCompileSnapshot(s *model.Snapshot, registry compile.Registry) compile.Snapshot {
	out := compile.Snapshot{
		ProjectID: s.ProjectID,
		Revision:  s.Revision,
		Nodes:     make([]compile.Node, len(s.Nodes)),
		Edges:     make([]compile.Edge, len(s.Edges)),
		Registry:  registry,
	}
	for i, n := range s.Nodes {
		out.Nodes[i] = compile.Node{ID: n.ID, ParentID: n.ParentID, Kind: n.Kind, KindVersion: n.KindVersion, Slug: n.Slug, Config: slices.Clone(n.Config)}
	}
	for i, e := range s.Edges {
		out.Edges[i] = compile.Edge{ID: e.ID, FromNode: e.FromNode, FromPort: e.FromPort, ToNode: e.ToNode, ToPort: e.ToPort, Config: slices.Clone(e.Config)}
	}
	return out
}
