package kinds

import (
	"encoding/json"
	"fmt"

	"github.com/lawzava/schematic/model"
)

// The tables of every data block of a project live in one SQLite file per
// environment (decision #32), so a table name is unique in the project, as
// SQLite compares names: ASCII case folding (sqliteName). reconcile/sqlite
// refuses a clash when it plans; checkTableNames refuses it when it is
// written (issue #126).
//
// Like the M6 call check, only names the change writes are checked: a table
// the change adds, or whose name it changes. A model stored with a clash
// keeps loading and its other edits pass; the plan then fails the blocks
// that clash. A restore is not checked here (ValidateChange).

// tableEntry is one table of a data block in a graph.
type tableEntry struct {
	node     model.Node
	index    int
	id, name string
	written  bool // the change adds the table or changes its name
	added    bool // the table's ID is new in its block
}

// checkTableNames returns, by node ID, the problems of the table names that
// the change from before to the final graph (nodes) writes.
func checkTableNames(nodes []model.Node, before ModelView) map[string][]Problem {
	var entries []tableEntry
	for _, n := range nodes {
		if n.Kind != "data" {
			continue
		}
		old := map[string]string{}
		if b, ok := before.Node(n.ID); ok && b.Kind == n.Kind {
			for _, t := range dataTables(b.Config) {
				old[t.ID] = t.Name
			}
		}
		for i, t := range dataTables(n.Config) {
			was, existed := old[t.ID]
			entries = append(entries, tableEntry{node: n, index: i, id: t.ID, name: t.Name, written: !existed || was != t.Name, added: !existed})
		}
	}
	byName, byID := map[string][]int{}, map[string][]int{}
	for i, e := range entries {
		byName[sqliteName(e.name)] = append(byName[sqliteName(e.name)], i)
		byID[e.id] = append(byID[e.id], i)
	}
	out := map[string][]Problem{}
	// A stable ID is unique in its block (validateStableIDs); the plan
	// needs a table's ID unique in the project too.
	for i, e := range entries {
		if !e.added {
			continue
		}
		for _, j := range byID[e.id] {
			if o := entries[j]; o.node.ID != e.node.ID && (!o.added || j < i) {
				out[e.node.ID] = append(out[e.node.ID], Problem{NodeID: e.node.ID, Path: fmt.Sprintf("/tables/%d/id", e.index),
					Message: fmt.Sprintf("Table ID %q is already used by a table of data block %q. Table IDs are shared by all data blocks of a project: choose another ID.", e.id, nodeName(o.node))})
				break
			}
		}
	}
	for i, e := range entries {
		if !e.written {
			continue
		}
		// The table the name clashes with: one the change leaves as it was,
		// else an earlier one the change writes too (so a pair of new
		// tables is reported once).
		other := -1
		for _, j := range byName[sqliteName(e.name)] {
			if j == i {
				continue
			}
			if !entries[j].written {
				other = j
				break
			}
			if j < i && other < 0 {
				other = j
			}
		}
		if other < 0 {
			continue
		}
		o := entries[other]
		msg := fmt.Sprintf("Table name %q is already used by data block %q. Table names are shared by all data blocks of a project: choose another name.", e.name, nodeName(o.node))
		if o.node.ID == e.node.ID {
			msg = fmt.Sprintf("Table name %q is already used by another table of data block %q. Choose another name.", e.name, nodeName(o.node))
		}
		out[e.node.ID] = append(out[e.node.ID], Problem{NodeID: e.node.ID, Path: fmt.Sprintf("/tables/%d/name", e.index), Message: msg})
	}
	return out
}

func dataTables(raw json.RawMessage) []struct{ ID, Name string } {
	var cfg struct{ Tables []struct{ ID, Name string } }
	_ = json.Unmarshal(raw, &cfg)
	return cfg.Tables
}
