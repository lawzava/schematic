package kinds_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/runtime/egress"
)

func integrationNode(cfg string) model.Node {
	return model.Node{ID: "mail", Kind: "integration", KindVersion: 1, Slug: "mail", Config: json.RawMessage(cfg)}
}

// validate runs the schema and the kind's own checks, as a model write does.
func validate(r *kinds.Registry, cfg string) error {
	if problems := r.Validate(integrationNode(cfg), nil); len(problems) > 0 {
		return errors.New(problems[0].Message)
	}
	return nil
}

// M4.6: the integration kind carries the preset fields and the names of its
// credentials; nothing else.
func TestM46IntegrationPresetConfig(t *testing.T) {
	r := kinds.New()
	tests := []struct {
		raw   string
		valid bool
	}{
		{`{"preset":"email","from":"App <app@example.test>","replyTo":"help@example.test","credentials":{"apiKey":"MAIL_KEY"}}`, true},
		{`{"preset":"http-api","baseURL":"https://api.example.test/v1","auth":"bearer","credentials":{"token":"API_TOKEN"},"headers":{"Accept":"application/json"}}`, true},
		{`{"preset":"http-api","baseURL":"https://api.example.test","auth":"header","authHeader":"X-Api-Key","credentials":{"token":"API_TOKEN"}}`, true},
		{`{"preset":"http-api","baseURL":"https://api.example.test","auth":"basic","credentials":{"username":"API_USER","password":"API_PASS"}}`, true},
		{`{"preset":"http-api","auth":"digest"}`, false},
		{`{"preset":"email","credentials":{"smtpHost":"x"}}`, false},
		// The credential field holds a name, never an empty or absurd one.
		{`{"preset":"email","credentials":{"apiKey":""}}`, false},
		{`{"preset":"email","credentials":{"apiKey":"has space"}}`, false},
		{`{"preset":"email","from":"not an address"}`, false},
		{`{"preset":"email","replyTo":"nope"}`, false},
		{`{"preset":"http-api","baseURL":"ftp://api.example.test"}`, false},
		{`{"preset":"http-api","baseURL":"https://user:pw@api.example.test"}`, false},
		{`{"preset":"http-api","baseURL":"https://api.example.test/v1?key=1"}`, false},
		{`{"preset":"http-api","baseURL":"/relative"}`, false},
		{`{"preset":"http-api","baseURL":"https://api.example.test","authHeader":"bad header"}`, false},
		// A secret pasted into the default headers would land in the model.
		{`{"preset":"http-api","baseURL":"https://api.example.test","headers":{"Authorization":"Bearer abc"}}`, false},
		{`{"preset":"http-api","baseURL":"https://api.example.test","headers":{"X-Api-Key":"abc"}}`, false},
		{`{"preset":"http-api","baseURL":"https://api.example.test","headers":{"Host":"evil.example.test"}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			err := validate(r, tt.raw)
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%v, error=%v", tt.valid, err)
			}
		})
	}
}

func compileIntegration(t *testing.T, cfg string) compile.Resource {
	t.Helper()
	snap := compile.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: []compile.Node{
		{ID: "mail", Kind: "integration", KindVersion: 1, Slug: "mail", Config: json.RawMessage(cfg)},
	}}
	g, problems := compile.Compile(snap, compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	for _, r := range g.Resources {
		if r.Kind == "integration.preset" {
			return r
		}
	}
	t.Fatalf("no integration.preset resource in %+v", g.Resources)
	return compile.Resource{}
}

// The resource names credentials and never holds a value: the compiler does
// not even see environment secrets.
func TestM46IntegrationCompilesPresetResource(t *testing.T) {
	r := compileIntegration(t, `{"preset":"http-api","baseURL":"https://api.example.test/v1","auth":"bearer","credentials":{"token":"API_TOKEN"},"headers":{"Accept":"application/json"}}`)
	if r.Key != "mail/preset" || r.Owner != "mail" {
		t.Fatalf("resource = %+v", r)
	}
	var spec struct {
		Integration, Slug, Preset, BaseURL, Auth string
		Headers, Credentials                     map[string]string
	}
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Integration != "mail" || spec.Slug != "mail" || spec.Preset != "http-api" || spec.BaseURL != "https://api.example.test/v1" ||
		spec.Auth != "bearer" || spec.Credentials["token"] != "API_TOKEN" || spec.Headers["Accept"] != "application/json" {
		t.Fatalf("spec = %s", r.Spec)
	}
	// Defaults come through for a minimal config.
	r = compileIntegration(t, `{"preset":"email"}`)
	if !strings.Contains(string(r.Spec), `"preset":"email"`) {
		t.Fatalf("spec = %s", r.Spec)
	}
}

// The header-name rule of the kind and the redaction of egress must agree: a
// header the kind allows as a default must be one egress shows in a record,
// and an authentication header must be one egress hides.
func TestM46HeaderRuleAgreesWithEgressRedaction(t *testing.T) {
	r := kinds.New()
	for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "X-Auth-Token", "X-Secret", "Api-Key", "X-Session-Id", "X-Signature", "X-Credential", "X-Private", "Password", "apikey", "access-key"} {
		err := validate(r, `{"preset":"http-api","baseURL":"https://api.example.test","headers":{"`+name+`":"v"}}`)
		if err == nil {
			t.Errorf("default header %q was allowed", name)
		}
		if !egress.Sensitive(name) {
			t.Errorf("egress shows %q", name)
		}
	}
	for _, name := range []string{"Accept", "Content-Type", "X-Request-Id", "User-Agent", "X-Tenant"} {
		if err := validate(r, `{"preset":"http-api","baseURL":"https://api.example.test","headers":{"`+name+`":"v"}}`); err != nil {
			t.Errorf("default header %q refused: %v", name, err)
		}
		if egress.Sensitive(name) {
			t.Errorf("egress hides %q", name)
		}
	}
}
