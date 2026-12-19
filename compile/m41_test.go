package compile_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	compiler "github.com/lawzava/schematic/compile"
)

// M4.1: a users block compiles to a users.auth resource that the auth runtime
// serves; the roles are in the spec by name.
func TestM41UsersCompileToAuthResource(t *testing.T) {
	m := story()
	m.Nodes[1].Config = json.RawMessage(`{"roles":[{"id":"role-admin","name":"admin"},{"id":"role-member","name":"member"}],"signupRoles":["member"]}`)
	r := resource(t, m, stack(), environment("draft"), "users/auth")
	if r.Kind != "users.auth" || r.Owner != "users" {
		t.Fatalf("resource %+v", r)
	}
	want := map[string]any{
		"provider":    "email-password",
		"roles":       []any{map[string]any{"id": "role-admin", "name": "admin"}, map[string]any{"id": "role-member", "name": "member"}},
		"signupRoles": []any{"member"},
	}
	if got := specObject(t, r.Spec); !reflect.DeepEqual(got, want) {
		t.Fatalf("spec %v, want %v", got, want)
	}
	// Defaults: no roles, no signup roles.
	r = resource(t, story(), stack(), environment("draft"), "users/auth")
	if got := specObject(t, r.Spec); !reflect.DeepEqual(got, map[string]any{"provider": "email-password", "roles": []any{}, "signupRoles": []any{}}) {
		t.Fatalf("default spec %v", got)
	}
}

func TestM41SignupRolesMustBeDefined(t *testing.T) {
	m := story()
	m.Nodes[1].Config = json.RawMessage(`{"roles":[{"id":"role-member","name":"member"}],"signupRoles":["admin"]}`)
	g, problems := compiler.Compile(m, stack(), environment("draft"))
	found := false
	for _, p := range problems {
		found = found || (p.NodeID == "users" && strings.Contains(p.Message, "admin"))
	}
	if len(g.Resources) != 0 || !found {
		t.Fatalf("graph=%+v problems=%+v", g, problems)
	}
}

// M4.1: an identity edge is a binding the runtime and Caddy act on; access
// policies name the users block of their consumer.
func TestM41IdentityEdgeCompilesToBinding(t *testing.T) {
	m := story()
	b := resource(t, m, stack(), environment("draft"), "frontend/identity.front-users")
	if b.Kind != "auth.binding" || b.Owner != "frontend" {
		t.Fatalf("binding %+v", b)
	}
	if got := specObject(t, b.Spec); !reflect.DeepEqual(got, map[string]any{"consumer": "frontend", "users": "users"}) {
		t.Fatalf("binding spec %v", got)
	}
	g, _ := compiler.Compile(m, stack(), environment("draft"))
	var dep bool
	for _, e := range g.Edges {
		dep = dep || (e.From == "frontend/identity.front-users" && e.To == "users/auth")
	}
	if !dep {
		t.Fatalf("binding does not depend on users/auth: %+v", g.Edges)
	}
	policy := specObject(t, resource(t, m, stack(), environment("draft"), "frontend/access.front-data").Spec)
	if policy["users"] != "users" {
		t.Fatalf("frontend policy lacks its users block: %v", policy)
	}
	// The logic block has no identity edge here: its policy names none.
	logic := specObject(t, resource(t, m, stack(), environment("draft"), "report/access.report-data").Spec)
	if _, has := logic["users"]; has {
		t.Fatalf("policy without an identity edge names a users block: %v", logic)
	}
}

func TestM41ConsumerWithTwoUsersBlocksIsRejected(t *testing.T) {
	m := story()
	m.Nodes = append(m.Nodes, node("users2", "users", "", "staff", `{}`))
	m.Edges = append(m.Edges, compiler.Edge{ID: "front-users2", FromNode: "frontend", FromPort: "identity", ToNode: "users2", ToPort: "identity", Config: json.RawMessage(`{}`)})
	g, problems := compiler.Compile(m, stack(), environment("draft"))
	if len(g.Resources) != 0 || len(problems) == 0 || !strings.Contains(problems[0].Message, "more than one users block") {
		t.Fatalf("graph=%+v problems=%+v", g, problems)
	}
}
