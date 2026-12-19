package form

import (
	"encoding/json"
	"strings"

	"github.com/lawzava/schematic/internal/sqldefault"
)

// columnType is the type of the data column whose default is at path in cfg:
// path is ".../columns/<i>/default". ok is false for any other path.
func columnType(cfg json.RawMessage, path string) (typ string, ok bool) {
	toks := Tokens(path)
	n := len(toks)
	if n < 3 || toks[n-1] != "default" || toks[n-3] != "columns" {
		return "", false
	}
	raw, found := Lookup(cfg, path[:strings.LastIndex(path, "/")]+"/type")
	if !found || json.Unmarshal(raw, &typ) != nil {
		return "", false
	}
	return typ, true
}

// ColumnDefault reads a data column's default by the column's type, as kinds
// does when the default is written (internal/sqldefault, issue #126): unknown
// typed into a text column is sent as 'unknown'. The inspector then sends what
// the server stores, so the person's own write is recognized as theirs and
// their next edit does not read as a change made elsewhere. A path that is
// not ".../columns/<i>/default", and a value the column cannot take
// (DefaultProblem), are returned unchanged.
func ColumnDefault(cfg json.RawMessage, path string, val json.RawMessage) json.RawMessage {
	typ, ok := columnType(cfg, path)
	if !ok || len(val) == 0 {
		return val
	}
	out, err := sqldefault.Normalize(typ, val)
	if err != nil {
		return val
	}
	return out
}

// DefaultProblem is why the server refuses val as the default of the data
// column at path in cfg, in its words after "Not saved: ", or "" when it
// takes it (or path is no
// data column default: the server decides). The inspector shows it next to
// the Default field and sends nothing, so a refused value never reads as
// saved.
func DefaultProblem(cfg json.RawMessage, path string, val json.RawMessage) string {
	typ, ok := columnType(cfg, path)
	if !ok {
		return ""
	}
	return typeProblem(typ, val)
}

// NewColumnDefaultProblem is DefaultProblem for the add form of a list at
// listPath: item is the new column, with its own type.
func NewColumnDefaultProblem(listPath string, item json.RawMessage) string {
	toks := Tokens(listPath)
	if len(toks) == 0 || toks[len(toks)-1] != "columns" {
		return ""
	}
	var c struct {
		Type    string
		Default json.RawMessage
	}
	if json.Unmarshal(item, &c) != nil {
		return ""
	}
	return typeProblem(c.Type, c.Default)
}

func typeProblem(typ string, val json.RawMessage) string {
	if len(val) == 0 {
		return ""
	}
	if _, err := sqldefault.Normalize(typ, val); err != nil {
		return "Not saved: " + err.Error() + "."
	}
	return ""
}
