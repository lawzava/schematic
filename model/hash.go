package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Hash is the semantic hash of the snapshot: SHA-256 over its canonical JSON.
// The revision number is not part of it, so two snapshots with equal content
// hash equal. Layout, ink, notes and provenance are not in a Snapshot and
// therefore not in the hash (section 6.2).
func (sn *Snapshot) Hash() string {
	b, err := sn.CanonicalJSON()
	if err != nil {
		panic(err) // plain structs of strings and raw JSON
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CanonicalJSON is the model of a generation: the nodes and edges with their
// configs in canonical form (sorted keys, no spacing), the exact bytes the
// semantic hash covers. Layout, ink, notes and provenance are not in it. A
// config names an environment secret by name only, so no secret value is in
// it either (M12).
func (sn *Snapshot) CanonicalJSON() ([]byte, error) {
	type hashed struct {
		Nodes []Node `json:"nodes"`
		Edges []Edge `json:"edges"`
	}
	nodes := make([]Node, len(sn.Nodes))
	copy(nodes, sn.Nodes)
	edges := make([]Edge, len(sn.Edges))
	copy(edges, sn.Edges)
	// Canonicalize the embedded configs so key order and spacing cannot matter.
	for i := range nodes {
		nodes[i].Config = canonRaw(nodes[i].Config)
	}
	for i := range edges {
		edges[i].Config = canonRaw(edges[i].Config)
	}
	return json.Marshal(hashed{nodes, edges})
}

func canonRaw(raw json.RawMessage) json.RawMessage {
	v, err := decodeJSON(raw)
	if err != nil {
		return raw
	}
	return canonicalJSON(v)
}

// SemanticHash returns the semantic hash of the project's head state.
func (s *Store) SemanticHash(ctx context.Context, projectID string) (string, error) {
	snap, err := s.Snapshot(ctx, projectID)
	if err != nil {
		return "", err
	}
	return snap.Hash(), nil
}
