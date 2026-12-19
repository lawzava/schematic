package main

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/ui/starter"
)

func TestStarterPollConflictIsAtomic(t *testing.T) {
	e := newDraftEnv(t)
	e.apply(model.NodeAdd{Kind: "logic", Slug: "votes"})
	head := e.head()
	change, err := starter.Poll("tab", "start", head, "Ready?", func() string {
		id, err := e.app.store.NewID()
		if err != nil {
			t.Fatal(err)
		}
		return id
	})
	if err != nil {
		t.Fatal(err)
	}
	code, out := e.send("POST", e.apiURL("/changes"), json.RawMessage(change))
	if code < 400 || code >= 500 || e.head() != head {
		t.Fatalf("conflicting change = %d %v; head %d", code, out, e.head())
	}
	snapshot, err := e.app.store.Snapshot(t.Context(), e.app.project)
	if err != nil || len(snapshot.Nodes) != 1 || snapshot.Nodes[0].Slug != "votes" || len(snapshot.Edges) != 0 {
		t.Fatalf("after conflict: %+v, %v", snapshot, err)
	}
}

func TestStarterPoll(t *testing.T) {
	e := newDraftEnv(t)
	b := newBrowser(t)
	question := `Tea & <script> " + string(input) + " \ '🍵'?`
	head := e.head()
	n := 0
	change, err := starter.Poll("tab", "start", head, question, func() string {
		n++
		return fmt.Sprintf("%026d", n)
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // Retrying the same request must not add another poll.
		code, out := e.send("POST", e.apiURL("/changes"), json.RawMessage(change))
		if code != 200 || e.head() != head+1 {
			t.Fatalf("change = %d %v; head %d", code, out, e.head())
		}
	}
	e.draftApplied()
	layouts, err := e.app.store.Layouts(t.Context(), e.app.project)
	if err != nil || len(layouts) != 2 || (layouts[0].X == layouts[1].X && layouts[0].Y == layouts[1].Y) {
		t.Fatalf("poll layout: %+v, %v", layouts, err)
	}
	check := func(env string, yes, no int) {
		t.Helper()
		code, body, h := b.do("GET", e.apps+"/"+env+"/poll/vote", "")
		if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/html") || h.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s vote: %d %v %s", env, code, h, body)
		}
		for _, want := range []string{html.EscapeString(question), `method="post" action="yes"`, `method="post" action="no"`,
			fmt.Sprintf("<dt>Yes</dt><dd>%d</dd>", yes), fmt.Sprintf("<dt>No</dt><dd>%d</dd>", no)} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing %s: %s", env, want, body)
			}
		}
	}
	vote := func(env, choice string) {
		t.Helper()
		code, body, h := b.do("POST", e.apps+"/"+env+"/poll/"+choice, "", "Content-Type", "application/x-www-form-urlencoded")
		if code != 303 || h.Get("Location") != "vote" {
			t.Fatalf("vote = %d %v %s", code, h, body)
		}
	}
	check("draft", 0, 0)
	vote("draft", "yes")
	vote("draft", "yes")
	vote("draft", "no")
	check("draft", 2, 1)
	snap, err := e.app.store.Snapshot(t.Context(), e.app.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range snap.Nodes {
		if node.Kind != "step.respond" || node.Slug != "page" {
			continue
		}
		var config struct{ Body string }
		if err := json.Unmarshal(node.Config, &config); err != nil {
			t.Fatal(err)
		}
		if kind, text, ok := starter.PageText(config.Body); !ok || kind != "poll" || text != question {
			t.Fatalf("stored poll: %q %q %v", kind, text, ok)
		}
		question = "Coffee instead?"
		next, err := starter.WithPageText(config.Body, question)
		if err != nil {
			t.Fatal(err)
		}
		patch, err := json.Marshal(map[string]string{"body": next})
		if err != nil {
			t.Fatal(err)
		}
		e.apply(model.NodeConfigure{ID: node.ID, Patch: patch})
		e.draftApplied()
	}
	if question != "Coffee instead?" {
		t.Fatal("no poll page")
	}
	check("draft", 2, 1)
	e.promote()
	check("prod", 0, 0)
	vote("prod", "no")
	check("prod", 0, 1)
	check("draft", 2, 1)
	code, out := e.send("GET", e.ui.URL+"/api/links", nil)
	routes, _ := out["routes"].([]any)
	if code != 200 || len(routes) != 2 {
		t.Fatalf("links = %d %v", code, out)
	}
	for i, env := range []string{"draft", "prod"} {
		route, _ := routes[i].(map[string]any)
		if route["path"] != "/"+env+"/poll/vote" || route["method"] != "GET" {
			t.Fatalf("unexpected link: %v", route)
		}
	}
}
