package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/lawzava/schematic/ui/starter"
)

func TestStarterWaitlist(t *testing.T) {
	e := newDraftEnv(t)
	b := newBrowser(t)
	n := 0
	change, err := starter.Waitlist("tab", "start", e.head(), `Join <now>`, func() string {
		n++
		return fmt.Sprintf("%026d", n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := e.send("POST", e.apiURL("/changes"), json.RawMessage(change)); code != 200 {
		t.Fatalf("change: %d %v", code, out)
	}
	e.draftApplied()
	snap, err := e.app.store.Snapshot(t.Context(), e.app.project)
	if err != nil {
		t.Fatal(err)
	}
	var block, table string
	for _, node := range snap.Nodes {
		if node.Kind == "data" {
			var cfg struct{ Tables []struct{ ID string } }
			if err := json.Unmarshal(node.Config, &cfg); err != nil || len(cfg.Tables) != 1 {
				t.Fatal(string(node.Config))
			}
			block, table = node.ID, cfg.Tables[0].ID
		}
	}
	path := "/api/rows?block=" + block + "&table=" + table + "&env="
	join := e.apps + "/draft/waitlist/join"
	code, page, _ := b.do("GET", join, "")
	if code != 200 || !strings.Contains(page, "Join &lt;now&gt;") || !strings.Contains(page, `name="email"`) || !strings.Contains(page, `method="post"`) {
		t.Fatalf("join: %d %s", code, page)
	}
	email := "first+test" + "@" + "example.invalid"
	form := "email=" + url.QueryEscape(email)
	const mime = "application/x-www-form-urlencoded"
	for _, raw := range []string{
		"", "email=no", "email=a%40b", form + "&email=x", form + "&bad=%", form + "&other=y",
		"email=a..b%40test.invalid", "email=" + strings.Repeat("x", 65) + "%40test.invalid",
		"email=a%40" + strings.Repeat("longdomain.", 24) + "invalid",
	} {
		code, body, _ := b.do("POST", join, raw, "Content-Type", mime)
		if code != 400 || !strings.Contains(body, "email") || strings.Contains(body, email) {
			t.Fatalf("invalid %s: %d %s", raw, code, body)
		}
	}
	if code, body, _ := b.do("POST", join, `{"email":"x"}`); code != 400 {
		t.Fatalf("JSON: %d %s", code, body)
	}
	code, body, h := b.do("POST", join, form, "Content-Type", mime)
	if code != 303 || h.Get("Location") != "join?joined=1" || strings.Contains(body, email) {
		t.Fatalf("submit: %d %s %v", code, body, h)
	}
	code, body, _ = b.do("GET", join+"?joined=1", "")
	if code != 200 || !strings.Contains(body, "Thanks") || strings.Contains(body, email) {
		t.Fatalf("thanks: %d %s", code, body)
	}
	e.promote()
	for _, env := range []string{"draft", "prod"} {
		code, body, h := b.do("GET", e.ui.URL+path+env, "")
		if code != 200 || h.Get("Cache-Control") != "no-store" || (env == "draft" && body != `{"rows":[{"email":"`+email+`","id":1}]}`) || (env == "prod" && body != `{"rows":[]}`) {
			t.Fatalf("%s rows: %d %s %v", env, code, body, h)
		}
	}
	for _, suffix := range []string{"draft&env=prod", "bad", "draft&after=no", "draft&where=x", "draft&x=%", "draft&after=1&after=2"} {
		if code, body, _ := b.do("GET", e.ui.URL+path+suffix, ""); code != 400 || strings.Contains(body, email) {
			t.Fatalf("invalid rows %s: %d %s", suffix, code, body)
		}
	}
	for _, target := range []string{
		e.apps + path + "draft", e.apps + path + "prod", e.apps + "/draft/waitlist/data/tables/signups",
		e.ui.URL + strings.Replace(path, block, table, 1) + "draft",
		e.ui.URL + strings.Replace(path, table, "signups", 1) + "draft",
	} {
		if code, body, _ := b.do("GET", target, ""); code < 400 || strings.Contains(body, email) {
			t.Fatalf("unexpected access: %d %s", code, body)
		}
	}
	if code, _, _ := b.do("POST", e.ui.URL+path+"draft", ""); code != 405 {
		t.Fatalf("POST rows: %d", code)
	}
}
