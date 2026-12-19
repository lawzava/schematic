package kinds_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/lawzava/schematic/kinds"
)

func TestPrototypeCatalog(t *testing.T) {
	r := kinds.New()
	want := []string{"data", "frontend", "integration", "logic", "step.call", "step.code", "step.condition", "step.map", "step.respond", "trigger.event", "trigger.http", "trigger.schedule", "users"}
	var ids []string
	for _, p := range r.Palette() {
		ids = append(ids, p.ID)
		if p.Version != 1 || p.DisplayName == "" {
			t.Errorf("incomplete entry: %+v", p)
		}
		parent := ""
		if p.Layer == kinds.Content {
			parent = "logic"
		}
		if err := r.ValidateParent(p.ID, p.Version, parent); err != nil {
			t.Error(err)
		}
		wrongParent := "data"
		if err := r.ValidateParent(p.ID, p.Version, wrongParent); err == nil {
			t.Errorf("%s allowed parent %s", p.ID, wrongParent)
		}
		if _, err := r.Config(p.ID, 1, nil); err != nil {
			t.Errorf("%s defaults: %v", p.ID, err)
		}
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("catalog = %v, want %v", ids, want)
	}
	if err := r.ValidateParent("missing", 1, ""); err == nil {
		t.Error("unknown kind has allowed parent")
	}
	if err := r.ValidateParent("data", 2, ""); err == nil {
		t.Error("unknown version has allowed parent")
	}
}

func TestPrototypeSchemasAndDefaults(t *testing.T) {
	r := kinds.New()
	tests := []struct {
		kind, raw string
		valid     bool
	}{
		{"frontend", `{"mode":"opaque","source":{"type":"zip","upload":"artifact"}}`, true},
		{"frontend", `{"mode":"managed"}`, false},
		{"frontend", `{"source":{"type":"image"}}`, false},
		{"frontend", `{"code":"ignored"}`, false},
		{"data", `{"tables":[{"id":"table-1","name":"orders","columns":[{"id":"col-1","name":"amount","type":"integer"}],"access":{"read":"owner","write":"logic-only"}}]}`, true},
		{"data", `{"tables":[{"name":"orders"}]}`, false},
		{"data", `{"tables":[{"id":"table-1","name":"orders","columns":[{"id":"col-1","name":"amount","type":"invalid"}]}]}`, false},
		{"data", `{"tables":"orders"}`, false},
		{"users", `{"provider":"email-password","roles":[{"id":"role-1","name":"member"}]}`, true},
		{"users", `{"provider":"oauth"}`, false},
		{"users", `{"roles":[{"id":"role-1","name":"member"}],"signupRoles":["member"]}`, true},
		{"integration", `{"preset":"email","credentials":{"apiKey":"MAIL_KEY"}}`, true},
		{"integration", `{"preset":"http-api","baseURL":"https://example.invalid"}`, true},
		{"integration", `{"preset":"stripe"}`, false},
		{"integration", `{"preset":"webhook-in"}`, false},
		{"logic", `{"timeoutSeconds":0}`, false},
		{"trigger.http", `{"method":"INVALID"}`, false},
		{"trigger.schedule", `{"cron":"0 2 * * *","timezone":"UTC"}`, true},
		{"step.code", `{"language":"javascript"}`, false},
		{"step.code", `{"source":"package main","language":"go"}`, true},
		{"data", `null`, false}, {"data", `[]`, false}, {"data", `{"tables":`, false},
	}
	for _, tt := range tests {
		t.Run(tt.kind+"/"+tt.raw, func(t *testing.T) {
			_, err := r.Config(tt.kind, 1, json.RawMessage(tt.raw))
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%v, error=%v", tt.valid, err)
			}
		})
	}
	got, err := r.Config("frontend", 1, nil)
	if err != nil || string(got) != `{"mode":"opaque"}` {
		t.Fatalf("frontend defaults = %s, %v", got, err)
	}
	got, err = r.Config("data", 1, json.RawMessage(`{"tables":[{"id":"t","name":"orders","columns":[{"id":"c","name":"total","type":"integer","nullable":true}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Tables []struct {
			Columns []struct {
				Nullable bool
				Primary  bool
			}
			Indexes []any
		}
	}
	if err := json.Unmarshal(got, &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Tables[0].Columns[0].Nullable || cfg.Tables[0].Columns[0].Primary || cfg.Tables[0].Indexes == nil {
		t.Fatalf("nested defaults/explicit values lost: %s", got)
	}
}

func TestCatalogPorts(t *testing.T) {
	want := map[string][]kinds.Port{
		"frontend":    {{"http", "http", kinds.Provide}, {"identity", "identity", kinds.Consume}, {"data-api", "data-api", kinds.Consume}, {"objects", "objects", kinds.Consume}, {"invoke", "invoke", kinds.Consume}},
		"users":       {{"identity", "identity", kinds.Provide}, {"events", "events", kinds.Provide}},
		"data":        {{"identity", "identity", kinds.Consume}, {"data-api", "data-api", kinds.Provide}, {"events", "events", kinds.Provide}},
		"logic":       {{"http", "http", kinds.Provide}, {"identity", "identity", kinds.Consume}, {"data-api", "data-api", kinds.Consume}, {"objects", "objects", kinds.Consume}, {"invoke", "invoke", kinds.Provide}, {"call", "invoke", kinds.Consume}, {"outbound", "outbound", kinds.Consume}, {"events", "events", kinds.Consume}},
		"integration": {{"outbound", "outbound", kinds.Provide}, {"events", "events", kinds.Provide}},
	}
	for _, p := range kinds.New().Palette() {
		if p.Layer != kinds.System {
			continue
		}
		ports := want[p.ID]
		slices.SortFunc(ports, func(a, b kinds.Port) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return 0
		})
		if !slices.Equal(p.Ports, ports) {
			t.Errorf("%s ports = %+v, want %+v", p.ID, p.Ports, ports)
		}
	}
}

func TestStableIDsAreUnique(t *testing.T) {
	v := kinds.NewValidator(kinds.New())
	tests := []struct{ kind, config string }{
		{"data", `{"tables":[{"id":"same","name":"one"},{"id":"same","name":"two"}]}`},
		{"data", `{"tables":[{"id":"table","name":"one","columns":[{"id":"same","name":"a","type":"text"},{"id":"same","name":"b","type":"text"}]}]}`},
		{"data", `{"tables":[{"id":"one","name":"one","columns":[{"id":"same","name":"a","type":"text"}]},{"id":"two","name":"two","columns":[{"id":"same","name":"b","type":"text"}]}]}`},
		{"data", `{"tables":[{"id":"same","name":"one","indexes":[{"id":"same","name":"idx","columns":[]}]}]}`},
		{"users", `{"roles":[{"id":"same","name":"one"},{"id":"same","name":"two"}]}`},
		{"users", `{"roles":[{"id":"same","name":"one"}],"profileFields":[{"id":"same","name":"field","type":"text"}]}`},
	}
	for _, tt := range tests {
		if err := validateNode(v, tt.kind, 1, json.RawMessage(tt.config)); err == nil {
			t.Errorf("duplicate IDs accepted: %s", tt.config)
		}
	}
	// Arbitrary application JSON defaults do not define model identities. (A
	// data column default is read by its type since issue #126; a profile
	// field's is not.)
	valid := `{"profileFields":[{"id":"column","name":"value","type":"text","default":{"id":"column"}}]}`
	if err := validateNode(v, "users", 1, json.RawMessage(valid)); err != nil {
		t.Fatal(err)
	}
}

// M4.1: a signup role must be one of the block's roles.
func TestUsersSignupRolesMustBeDefined(t *testing.T) {
	v := kinds.NewValidator(kinds.New())
	for _, config := range []string{
		`{"roles":[{"id":"role-1","name":"member"}],"signupRoles":["admin"]}`,
		`{"signupRoles":["member"]}`,
	} {
		if err := validateNode(v, "users", 1, json.RawMessage(config)); err == nil {
			t.Errorf("undefined signup role accepted: %s", config)
		}
	}
	ok := `{"roles":[{"id":"role-1","name":"member"}],"signupRoles":["member"]}`
	if err := validateNode(v, "users", 1, json.RawMessage(ok)); err != nil {
		t.Fatal(err)
	}
}
