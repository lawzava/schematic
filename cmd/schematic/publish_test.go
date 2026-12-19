package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile"
)

// Review P1: a failed Caddy reload must leave the old routes and the old Data
// API permissions in place; the Data API view changes only after Caddy loaded.
func TestM26FailedCaddyLoadKeepsTheOldDataAPIView(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	data, web := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	e.waitFor("applied", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == 2
	})
	if code, _, _ := e.get(e.apps + "/draft/web/data/tables/orders"); code != 200 {
		t.Fatalf("connected frontend: Data API = %d", code)
	}

	// The graph with the edge's permission revoked.
	snap, err := e.app.store.Snapshot(context.Background(), e.app.project)
	if err != nil {
		t.Fatal(err)
	}
	snap.Edges = nil
	g, problems := compile.Compile(toCompileSnapshot(snap, kinds.New()), compile.Stack{Version: compile.StackVersion},
		compile.EnvView{Name: "draft", Values: map[string]string{configKeyDataAPI: ""}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}

	d := e.app.draft
	d.mu.Lock()
	realLoad := d.load
	d.load = func([]byte) error { return errors.New("caddy: reload failed") }
	d.mu.Unlock()
	if err := d.publish(context.Background(), g); err == nil {
		t.Fatal("publish succeeded although Caddy failed to load")
	}
	if code, _, _ := e.get(e.apps + "/draft/web/data/tables/orders"); code != 200 {
		t.Fatalf("after a failed reload the old permissions are gone: Data API = %d, want 200", code)
	}

	d.mu.Lock()
	d.load = realLoad
	d.mu.Unlock()
	if err := d.publish(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.get(e.apps + "/draft/web/data/tables/orders"); code != 403 {
		t.Fatalf("after a successful reload the revoked edge still reads: Data API = %d, want 403", code)
	}
}

// Review P2: the static adapter (fetch and unpack, the likelier failure)
// applies before SQLite.
func TestM26StaticAppliesBeforeSQLite(t *testing.T) {
	e := newDraftEnv(t)
	var kindsInOrder []string
	for _, a := range e.app.draft.adapters {
		kindsInOrder = append(kindsInOrder, a.Kinds()[0])
	}
	if len(kindsInOrder) != 3 || kindsInOrder[0] != "static.site" || kindsInOrder[1] != "sqlite.table" || kindsInOrder[2] != "schedule" {
		t.Fatalf("adapter order = %v", kindsInOrder)
	}
	var _ []reconcile.Adapter = e.app.draft.adapters
}

// Review round 2, P2: auth state is part of the publish. A failed Caddy load
// leaves the users blocks and bindings of the old graph in place and existing
// sessions keep working; a later successful publish commits the new ones.
func TestM41FailedCaddyLoadKeepsTheOldAuthState(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "users", Slug: "users", Config: json.RawMessage(`{"roles":[{"id":"r-member","name":"member"}]}`)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	users, web := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "identity", To: users, ToPort: "identity", Config: json.RawMessage(`{}`)})
	e.waitFor("applied", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == 2
	})
	auth := e.apps + "/draft/web/auth"
	ada := newBrowser(t)
	if code, body, _ := ada.do("POST", auth+"/signup", `{"email":"ada@example.test","password":"`+m41AdaPW+`"}`); code != 201 || !strings.Contains(body, `"roles":[]`) {
		t.Fatalf("sign-up = %d %s", code, body)
	}

	// The graph in which every new user starts as a member.
	snap, err := e.app.store.Snapshot(context.Background(), e.app.project)
	if err != nil {
		t.Fatal(err)
	}
	for i := range snap.Nodes {
		if snap.Nodes[i].ID == users {
			snap.Nodes[i].Config = json.RawMessage(`{"roles":[{"id":"r-member","name":"member"}],"signupRoles":["member"]}`)
		}
	}
	g, problems := compile.Compile(toCompileSnapshot(snap, kinds.New()), compile.Stack{Version: compile.StackVersion},
		compile.EnvView{Name: "draft", Values: map[string]string{configKeyDataAPI: ""}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}

	d := e.app.draft
	d.mu.Lock()
	realLoad := d.load
	d.load = func([]byte) error { return errors.New("caddy: reload failed") }
	d.mu.Unlock()
	if err := d.publish(context.Background(), g); err == nil {
		t.Fatal("publish succeeded although Caddy failed to load")
	}
	// Still the old graph: the session lives, and a new user gets no role.
	if code, _, _ := ada.do("GET", auth+"/me", ""); code != 200 {
		t.Fatalf("existing session after a failed publish: me = %d", code)
	}
	bob := newBrowser(t)
	if code, body, _ := bob.do("POST", auth+"/signup", `{"email":"bob@example.test","password":"`+m41BobPW+`"}`); code != 201 || !strings.Contains(body, `"roles":[]`) {
		t.Fatalf("sign-up after a failed publish = %d %s (auth already uses the new graph)", code, body)
	}

	d.mu.Lock()
	d.load = realLoad
	d.mu.Unlock()
	if err := d.publish(context.Background(), g); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := ada.do("GET", auth+"/me", ""); code != 200 {
		t.Fatalf("existing session after a successful publish: me = %d", code)
	}
	carol := newBrowser(t)
	if code, body, _ := carol.do("POST", auth+"/signup", `{"email":"carol@example.test","password":"`+m41BobPW+`"}`); code != 201 || !strings.Contains(body, `"roles":["member"]`) {
		t.Fatalf("sign-up after a successful publish = %d %s", code, body)
	}
}
