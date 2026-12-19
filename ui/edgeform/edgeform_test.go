//go:build !js

package edgeform

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/ui/form"
)

// kindsBody is GET /api/kinds as the server builds it from the registry.
func kindsBody(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"edgeSchemas": kinds.New().EdgeSchemas()})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func schemas(t *testing.T) map[string]*form.Field {
	t.Helper()
	s, err := ParseSchemas(kindsBody(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestParseSchemasReadsTheRegistrysEdgeSchemas(t *testing.T) {
	s := schemas(t)
	da := s["data-api"]
	if da == nil {
		t.Fatalf("no data-api schema in %v", s)
	}
	if _, ok := s["identity"]; !ok {
		t.Fatalf("no identity schema: other capabilities have an (empty) schema too")
	}
	if _, err := ParseSchemas([]byte(`{"kinds":[]}`)); err == nil {
		t.Fatalf("a body without edgeSchemas must be an error")
	}
}

// TestM11DataAPIEdgeFormHasTablesAndMode: the data-api edge config (tables,
// mode) is edited through a checkbox list of the provider's tables and a mode
// select whose options come from the schema, never raw JSON.
func TestM11DataAPIEdgeFormHasTablesAndMode(t *testing.T) {
	ctl := Form(schemas(t)["data-api"], "data-api", []string{"orders", "customers"})
	var mode, tables *Control
	for i := range ctl {
		switch ctl[i].Key {
		case "mode":
			mode = &ctl[i]
		case "tables":
			tables = &ctl[i]
		}
	}
	if mode == nil || tables == nil || len(ctl) != 2 {
		t.Fatalf("controls = %+v", ctl)
	}
	if mode.Type != Select || tables.Type != Checks {
		t.Fatalf("types: mode %v tables %v", mode.Type, tables.Type)
	}
	var values, labels []string
	for _, o := range mode.Options {
		values = append(values, o.Value)
		labels = append(labels, o.Label)
	}
	if strings.Join(values, ",") != ",read,write,readwrite" {
		t.Fatalf("mode options %v", values)
	}
	for _, l := range labels {
		if l == "" || strings.Contains(l, "readwrite") {
			t.Fatalf("mode labels must be plain words: %q", labels)
		}
	}
	if len(tables.Options) != 2 || tables.Options[0].Value != "orders" || tables.Options[1].Value != "customers" {
		t.Fatalf("table options %+v", tables.Options)
	}
	// Tables come first: what is granted, then how.
	if ctl[0].Key != "tables" {
		t.Fatalf("order %v", ctl)
	}
}

// F4: names that differ only in characters an element ID cannot hold
// ("sales.eu", "sales-eu") still get distinct control keys, so a label never
// toggles another table's permission.
func TestTableOptionKeysAreUniqueForCollidingNames(t *testing.T) {
	names := []string{"sales.eu", "sales-eu", "sales eu", "sales_eu"}
	var tables *Control
	for _, c := range Form(schemas(t)["data-api"], "data-api", names) {
		if c.Key == "tables" {
			tables = &c
		}
	}
	seen := map[string]bool{}
	for i, o := range tables.Options {
		if o.Key == "" || seen[o.Key] || o.Value != names[i] {
			t.Fatalf("options %+v: keys must be non-empty and unique", tables.Options)
		}
		seen[o.Key] = true
		for _, r := range o.Key {
			if !(r >= '0' && r <= '9') {
				t.Fatalf("key %q is not safe in an element ID", o.Key)
			}
		}
	}
}

func TestFormOfACapabilityWithoutSettingsIsEmpty(t *testing.T) {
	if ctl := Form(schemas(t)["identity"], "identity", nil); len(ctl) != 0 {
		t.Fatalf("identity controls %+v", ctl)
	}
	if ctl := Form(nil, "identity", nil); len(ctl) != 0 {
		t.Fatalf("no schema: %+v", ctl)
	}
}

func TestFormShowsAnUnknownFieldReadOnly(t *testing.T) {
	f, err := form.ParseSchema([]byte(`{"type":"object","properties":{"limit":{"type":"integer"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ctl := Form(f, "other", nil)
	if len(ctl) != 1 || ctl[0].Type != ReadOnly || ctl[0].Key != "limit" {
		t.Fatalf("controls %+v", ctl)
	}
}

func TestDraftFromConfig(t *testing.T) {
	s := schemas(t)["data-api"]
	for _, c := range []struct {
		cfg    string
		mode   string
		all    bool
		tables []string
	}{
		{`{}`, "", true, nil},
		{``, "", true, nil},
		{`{"mode":"readwrite"}`, "readwrite", true, nil},
		{`{"tables":[],"mode":"read"}`, "read", false, []string{}},
		{`{"tables":["orders"]}`, "", false, []string{"orders"}},
	} {
		d := FromConfig(s, json.RawMessage(c.cfg))
		if d.Enums["mode"] != c.mode || d.AllTables != c.all || len(d.Tables) != len(c.tables) || (d.Tables == nil) != (c.tables == nil) {
			t.Errorf("%s: %+v", c.cfg, d)
		}
	}
}

func TestPatchIsAMergePatchOfWhatChanged(t *testing.T) {
	s := schemas(t)["data-api"]
	server := FromConfig(s, json.RawMessage(`{}`))
	if _, changed := server.Patch(server); changed {
		t.Fatalf("an unchanged draft has a patch")
	}
	d := server.Clone()
	d.Enums["mode"] = "readwrite"
	p, changed := d.Patch(server)
	if !changed || string(p) != `{"mode":"readwrite"}` {
		t.Fatalf("patch %s %v", p, changed)
	}
	d.AllTables, d.Tables = false, []string{"orders"}
	if p, _ = d.Patch(server); string(p) != `{"mode":"readwrite","tables":["orders"]}` {
		t.Fatalf("patch %s", p)
	}
	// Back to all tables and to no mode: both fields are removed, which is
	// what an omitted field means (all tables, read).
	server = FromConfig(s, json.RawMessage(`{"tables":["orders"],"mode":"write"}`))
	d = server.Clone()
	d.AllTables, d.Enums["mode"] = true, ""
	if p, _ = d.Patch(server); string(p) != `{"mode":null,"tables":null}` {
		t.Fatalf("patch %s", p)
	}
	// No table at all is an explicit empty list, never an omitted one.
	d = server.Clone()
	d.Tables = []string{}
	if p, _ = d.Patch(server); string(p) != `{"tables":[]}` {
		t.Fatalf("patch %s", p)
	}
	// The same tables in another order or case are no change.
	d = server.Clone()
	d.Tables = []string{"ORDERS"}
	if _, changed = d.Patch(server); changed {
		t.Fatalf("a case change of a table name is not a change")
	}
}

func TestNewDraftForTheLinkTool(t *testing.T) {
	s := schemas(t)
	d := NewDraft(s["data-api"], "data-api")
	if got := string(d.Config()); got != `{"mode":"readwrite"}` {
		t.Fatalf("a new data-api edge config = %s, want an explicit read and write grant on all tables", got)
	}
	if got := string(NewDraft(s["identity"], "identity").Config()); got != `{}` {
		t.Fatalf("a new identity edge config = %s", got)
	}
	d.AllTables, d.Tables = false, []string{"orders"}
	if got := string(d.Config()); got != `{"mode":"readwrite","tables":["orders"]}` {
		t.Fatalf("config %s", got)
	}
}

func TestGrantedMatchesTableNamesWithoutCase(t *testing.T) {
	d := Draft{Tables: []string{"Orders"}}
	if !d.Granted("orders") || d.Granted("customers") {
		t.Fatalf("Granted")
	}
	if !(Draft{AllTables: true}).Granted("anything") {
		t.Fatalf("all tables grants every table")
	}
}

func TestSummarySaysWhatTheEdgeGrants(t *testing.T) {
	s := schemas(t)["data-api"]
	tables := []string{"orders", "customers"}
	for _, c := range []struct{ cfg, want string }{
		{`{}`, "Frontend may only read every table in Data, also tables added later. Writes are refused."},
		{`{"mode":"readwrite"}`, "Frontend may read and write every table in Data, also tables added later."},
		{`{"mode":"write","tables":["orders"]}`, "Frontend may only write orders in Data. Reads are refused."},
		{`{"mode":"read","tables":["orders","customers"]}`, "Frontend may only read orders and customers in Data. Writes are refused."},
		{`{"mode":"readwrite","tables":[]}`, "Frontend may use no table in Data yet."},
	} {
		if got := Summary("data-api", "Frontend", "Data", FromConfig(s, json.RawMessage(c.cfg)), tables); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.cfg, got, c.want)
		}
	}
	if got := Summary("identity", "Frontend", "Users", Draft{}, nil); got != "Frontend uses sign-in from Users." {
		t.Errorf("identity: %q", got)
	}
}

func TestCapabilityLabelIsPlain(t *testing.T) {
	if CapabilityLabel("data-api") != "Data access" || CapabilityLabel("identity") != "Sign-in" || CapabilityLabel("custom") != "custom" {
		t.Fatalf("labels")
	}
}

func TestTableNames(t *testing.T) {
	got := TableNames(json.RawMessage(`{"tables":[{"id":"t1","name":"orders"},{"id":"t2","name":"customers"}]}`))
	if strings.Join(got, ",") != "orders,customers" {
		t.Fatalf("TableNames = %v", got)
	}
	if TableNames(json.RawMessage(`{}`)) != nil || TableNames(nil) != nil {
		t.Fatalf("no tables")
	}
}
