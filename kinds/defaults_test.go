package kinds_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

func defaultsConfig(columns ...string) string {
	return `{"tables":[{"id":"t-people","name":"people","columns":[` + strings.Join(columns, ",") + `]}]}`
}

func column(id, typ, def string) string {
	c := `{"id":"` + id + `","name":"` + id + `","type":"` + typ + `","nullable":true`
	if def != "" {
		c += `,"default":` + def
	}
	return c + `}`
}

// Issue #126 item 4: a column default is read by the column's type when it
// is written, from the inspector, the LLM, MCP or the API: text in a text
// column is the default text (quoted as a SQL literal), true and false in a
// boolean column are booleans, and a value the column cannot take is
// refused at once instead of failing the draft.
func TestColumnDefaultReadByColumnType(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, defaultsConfig(column("status", "text", `"unknown"`), column("note", "text", `"'kept'"`),
		column("name", "text", `"O'Brien"`), column("active", "boolean", `"true"`), column("age", "integer", `"5"`), column("score", "real", `1.5`))))
	got := f.nodeConfig(1)
	for _, want := range []string{`"default":"'unknown'"`, `"default":"'kept'"`, `"default":"'O''Brien'"`, `"default":true`, `"default":"5"`, `"default":1.5`} {
		if !strings.Contains(got, want) {
			t.Errorf("config %s lacks %s", got, want)
		}
	}
	f.invalid(`/tables/0/columns/4/default: Column "age": the default must be a number, for example 0, or NULL.`,
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(defaultsConfig(column("status", "text", `"unknown"`), column("note", "text", `"'kept'"`),
			column("name", "text", `"O'Brien"`), column("active", "boolean", `"true"`), column("age", "integer", `"five"`)))})
	f.invalid(`/tables/0/columns/0/default: Column "flag": the default must be true, false or NULL.`,
		node(2, "data", 0, `{"tables":[{"id":"t-x","name":"x","columns":[`+column("flag", "boolean", `"yes"`)+`]}]}`))
}

// Issue #126 item 4: a stored default that the change does not write keeps
// its value, also one the check would refuse now, so a model stored before
// the check keeps loading and its other fields stay editable.
func TestStoredColumnDefaultKept(t *testing.T) {
	f := storedOps(t, node(1, "data", 0, defaultsConfig(column("status", "text", `"unknown"`), column("age", "integer", `"five"`))))
	f.ok(model.NodeRename{ID: gid(1), Slug: "people"})
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(defaultsConfig(column("status", "text", `"unknown"`), column("age", "integer", `"five"`), column("extra", "text", `"x"`)))})
	got := f.nodeConfig(1)
	if !strings.Contains(got, `"default":"unknown"`) || !strings.Contains(got, `"default":"five"`) || !strings.Contains(got, `"default":"'x'"`) {
		t.Fatalf("config = %s", got)
	}
	// Writing the stored text default again reads it as text.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(defaultsConfig(column("status", "text", `"pending"`), column("age", "integer", `"five"`)))})
	if got := f.nodeConfig(1); !strings.Contains(got, `"default":"'pending'"`) {
		t.Fatalf("config = %s", got)
	}
}
