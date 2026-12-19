// Package snapshot is the deterministic text form of a generation (decisions
// #10 and #22, docs/block-catalog-and-model.md section 11): Export turns a
// generation's model into a tree of YAML and Go files, Repo commits such trees
// to a local git repository, one commit per generation, and Restore replaces a
// store's model with the whole tree of one generation.
//
// SQLite stays the only writable truth. The tree is read-only: Restore checks
// every file against the digests in generation.yaml and the semantic hash,
// and rejects any partial edit. Secrets never appear, because the model names
// them only.
package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/lawzava/schematic/model"
)

// Root is the directory that holds a snapshot inside a tree.
const Root = ".schematic"

// format is the version of the layout; Parse rejects any other.
const format = 1

// Paths inside Root.
const (
	generationFile = "generation.yaml"
	blocksDir      = "blocks"
	overridesFile  = "overrides.yaml"
	layoutFile     = "layout.yaml"
)

// Tree is a snapshot as files: slash-separated paths, each starting with
// Root, mapped to their bytes.
type Tree map[string][]byte

// Meta describes the generation a tree is the snapshot of.
type Meta struct {
	Env          string
	Seq          int64
	Revision     int64
	SemanticHash string
	StackVersion string
}

// Input is everything Export needs. Model holds the generation's nodes and
// edges (its canonical model JSON). Layout and Provenance are optional and
// presentational: layout.yaml places blocks again on restore, provenance
// becomes comments. Entries for nodes and edges that are not in Model are
// ignored.
type Input struct {
	Generation Meta
	Model      model.Snapshot
	Layout     []model.Layout
	Provenance []model.FieldSource
}

// Digest is the SHA-256 of a file, as generation.yaml lists it.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Message is the commit message of a generation's snapshot. Its trailer names
// the generation, so a writer can find the commit again (Repo.Find).
func Message(m Meta) string {
	return fmt.Sprintf("%s generation %d: revision %d\n\nSemantic hash: %s\nStack: %s\n\n%s %s\n",
		m.Env, m.Seq, m.Revision, m.SemanticHash, m.StackVersion, trailer, generationKey(m.Env, m.Seq))
}

// trailer is the commit trailer that names a generation as <env>/<seq>.
const trailer = "Schematic-Generation:"

func generationKey(env string, seq int64) string { return fmt.Sprintf("%s/%d", env, seq) }
