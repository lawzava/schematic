package form

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Block is a block as the inspector reads it.
type Block struct {
	ID          string          `json:"id"`
	Parent      string          `json:"parent"`
	Kind        string          `json:"kind"`
	KindVersion int             `json:"kindVersion"`
	Slug        string          `json:"slug"`
	DisplayName string          `json:"displayName"`
	Intent      string          `json:"intent"`
	Config      json.RawMessage `json:"config"`
}

// Actor is who wrote a note.
type Actor struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Session string `json:"session"`
}

// Note is one entry of a block's thread.
type Note struct {
	ID        string `json:"id"`
	Node      string `json:"node"`
	Actor     Actor  `json:"actor"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
	Resolved  bool   `json:"resolved"`
}

// SourceRow is the recorded source of one config path (the model's
// field_source rows; section 5).
type SourceRow struct {
	Path   string `json:"path"`
	Source string `json:"source"`
	// Rationale is why an LLM change set the field (M3.3); empty for other
	// sources.
	Rationale string `json:"rationale,omitempty"`
	// Derived marks a row RowFor made from the rows below a path that has no
	// row of its own (issue #108). It has no path, so nothing can reset it.
	Derived bool `json:"-"`
}

// Edge is an edge as the edge inspector reads it.
type Edge struct {
	ID       string          `json:"id"`
	From     string          `json:"from"`
	FromPort string          `json:"fromPort"`
	To       string          `json:"to"`
	ToPort   string          `json:"toPort"`
	Config   json.RawMessage `json:"config"`
}

// Model is what the inspector reads from a snapshot body.
type Model struct {
	Revision int64
	Seq      int64
	Nodes    map[string]Block
	Edges    map[string]Edge
	Notes    map[string][]Note
	// Sources holds the field source rows by owner ID. SourcesKnown is false
	// when the server's snapshot has no "fieldSources" member at all, so that
	// "no row" can mean "default" only when the server reports sources.
	Sources      map[string][]SourceRow
	SourcesKnown bool
}

// ParseModel decodes a snapshot response body.
func ParseModel(b []byte) (Model, error) {
	var w struct {
		Revision     int64                  `json:"revision"`
		Seq          int64                  `json:"seq"`
		Nodes        []Block                `json:"nodes"`
		Edges        []Edge                 `json:"edges"`
		Notes        map[string][]Note      `json:"notes"`
		FieldSources map[string][]SourceRow `json:"fieldSources"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return Model{}, fmt.Errorf("snapshot: %w", err)
	}
	m := Model{Revision: w.Revision, Seq: w.Seq, Nodes: make(map[string]Block, len(w.Nodes)),
		Notes: w.Notes, Sources: w.FieldSources, SourcesKnown: w.FieldSources != nil}
	for _, n := range w.Nodes {
		m.Nodes[n.ID] = n
	}
	m.Edges = make(map[string]Edge, len(w.Edges))
	for _, e := range w.Edges {
		m.Edges[e.ID] = e
	}
	return m, nil
}

// SourceOf says where the value at path of owner's config came from: the row
// at the path, else the nearest ancestor's row, else "default". ok is false
// when the server does not report sources.
func (m Model) SourceOf(owner, path string) (src string, ok bool) {
	row, ok := m.RowFor(owner, path)
	return row.Source, ok
}

// RowFor is SourceOf with the path of the row that decided it: that row's
// path is what field.reset takes. A field with no row of its own or of an
// ancestor takes the source its descendants' rows share, or "mixed" when they
// differ, as a Derived row with an empty path: the model records sources on
// leaves, so a JSON-kind field has rows only below it (issue #108). A field
// with no row at all is "default" with an empty path.
func (m Model) RowFor(owner, path string) (row SourceRow, ok bool) {
	if !m.SourcesKnown {
		return SourceRow{}, false
	}
	row = SourceRow{Source: "default"}
	best := -1
	var below []SourceRow
	for _, r := range m.Sources[owner] {
		if r.Path == path || strings.HasPrefix(path, r.Path+"/") {
			if len(r.Path) > best {
				row, best = r, len(r.Path)
			}
		} else if strings.HasPrefix(r.Path, path+"/") {
			below = append(below, r)
		}
	}
	if best >= 0 || len(below) == 0 {
		return row, true
	}
	row = SourceRow{Source: below[0].Source, Rationale: below[0].Rationale, Derived: true}
	for _, r := range below[1:] {
		if r.Source != row.Source {
			return SourceRow{Source: "mixed", Derived: true}, true
		}
		if r.Rationale != row.Rationale {
			row.Rationale = ""
		}
	}
	return row, true
}

// Pinned reports whether a source is a person's or agent's choice. Only such
// a field can be reset (section 5, rule 3).
func Pinned(src string) bool { return src == "user" || src == "agent" }
