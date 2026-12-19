package kinds

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/lawzava/schematic/internal/sqldefault"
	"github.com/lawzava/schematic/model"
)

// A column default is written as a person types it, by the inspector, the
// LLM, MCP or the API, and is read by the column's type (issue #126,
// internal/sqldefault): text in a text column is the default text, stored as
// a quoted SQL literal; a value the column cannot take is refused when it is
// written. Only defaults the change writes are read: a stored default keeps
// its value, so models stored before this rule keep loading and a restore
// keeps its configs (and its semantic hash).

// withDefaults reads the column defaults a write sets, before d's own
// rewrite.
func withDefaults(d Definition) Definition {
	next := d.Rewrite
	d.Rewrite = func(n model.Node, m ModelView) (json.RawMessage, error) {
		cfg, err := normalizeDefaults(n, m)
		if err != nil {
			return nil, err
		}
		n.Config = cfg
		if next == nil {
			return cfg, nil
		}
		return next(n, m)
	}
	return d
}

type defaultColumn struct {
	ID, Name, Type string
	Default        json.RawMessage
}

func defaultTables(raw json.RawMessage) []struct {
	ID      string
	Columns []defaultColumn
} {
	var cfg struct {
		Tables []struct {
			ID      string
			Columns []defaultColumn
		}
	}
	_ = json.Unmarshal(raw, &cfg)
	return cfg.Tables
}

func compactJSON(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// normalizeDefaults returns data node n's config with each default the
// write sets read by its column's type. A config without one is returned
// byte for byte.
func normalizeDefaults(n model.Node, m ModelView) (json.RawMessage, error) {
	stored := map[[2]string]string{}
	if s, ok := m.Node(n.ID); ok && n.ID != "" && s.Kind == n.Kind {
		for _, t := range defaultTables(s.Config) {
			for _, c := range t.Columns {
				if len(c.Default) > 0 {
					stored[[2]string{t.ID, c.ID}] = compactJSON(c.Default)
				}
			}
		}
	}
	type rewrite struct {
		table, column int
		value         json.RawMessage
	}
	var rewrites []rewrite
	var problems []Problem
	for i, t := range defaultTables(n.Config) {
		for j, c := range t.Columns {
			if len(c.Default) == 0 {
				continue
			}
			if was, ok := stored[[2]string{t.ID, c.ID}]; ok && was == compactJSON(c.Default) {
				continue
			}
			out, err := sqldefault.Normalize(c.Type, c.Default)
			if err != nil {
				problems = append(problems, Problem{NodeID: n.ID, Path: fmt.Sprintf("/tables/%d/columns/%d/default", i, j), Message: fmt.Sprintf("Column %q: %v.", c.Name, err)})
				continue
			}
			if compactJSON(out) != compactJSON(c.Default) {
				rewrites = append(rewrites, rewrite{i, j, out})
			}
		}
	}
	if len(problems) > 0 {
		return nil, problemError(problems)
	}
	if len(rewrites) == 0 {
		return n.Config, nil
	}
	var cfg map[string]any
	if err := decodeJSON(n.Config, &cfg); err != nil {
		return nil, err
	}
	// The schema-valid config has these arrays and objects at these indices.
	for _, r := range rewrites {
		var v any
		if err := decodeJSON(r.value, &v); err != nil {
			return nil, err
		}
		cfg["tables"].([]any)[r.table].(map[string]any)["columns"].([]any)[r.column].(map[string]any)["default"] = v
	}
	return json.Marshal(cfg)
}
