package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

func TestParseConfigDraftEgressAllow(t *testing.T) {
	c, err := parseConfig(nil, env(map[string]string{"SCHEMATIC_DRAFT_EGRESS_ALLOW": "api.example.test, sandbox.example.test:8443"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.DraftEgressAllow) != 2 || c.DraftEgressAllow[0] != "api.example.test" || c.DraftEgressAllow[1] != "sandbox.example.test:8443" {
		t.Fatalf("allow = %q", c.DraftEgressAllow)
	}
	c, err = parseConfig([]string{"-draft-egress-allow", "x.example.test"}, env(nil))
	if err != nil || len(c.DraftEgressAllow) != 1 {
		t.Fatalf("flag: %+v, %v", c, err)
	}
	if c, _ := parseConfig(nil, env(nil)); len(c.DraftEgressAllow) != 0 {
		t.Fatalf("default allowlist must be empty: %q", c.DraftEgressAllow)
	}
}

// M4.5 end to end: a logic block sends email and makes an HTTP request through
// its outbound edge, in a draft system served through Caddy. Nothing leaves
// the machine (a fake SMTP server and a fake web service see no connection),
// and the user reads both in the capture inbox through the API.
func TestM45DraftSendsOnlyToTheCaptureInbox(t *testing.T) {
	var smtp atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			smtp.Add(1)
			c.Close()
		}
	}()
	var web atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { web.Add(1) }))
	defer svc.Close()

	e := newDraftEnv(t)
	api := e.apply(model.NodeAdd{Kind: "logic", Slug: "api"}).IDs[0]
	mail := e.apply(model.NodeAdd{Kind: "integration", Slug: "mail", Config: json.RawMessage(`{"preset":"email"}`)}).IDs[0]
	hooks := e.apply(model.NodeAdd{Kind: "integration", Slug: "hooks", Config: json.RawMessage(`{"preset":"http-api","baseURL":"` + svc.URL + `"}`)}).IDs[0]
	// The edges come first: a step that calls a block without one is refused (M6).
	e.apply(
		model.EdgeConnect{From: api, FromPort: "outbound", To: mail, ToPort: "outbound"},
		model.EdgeConnect{From: api, FromPort: "outbound", To: hooks, ToPort: "outbound"},
	)
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	hook := node("trigger.http", "go", `{"method":"GET","path":"/go"}`)
	send := node("step.call", "send", `{"target":"mail","action":"send","input":{"from":"app@example.test","to":["ann@example.test"],"subject":"Welcome","text":"Hello"}}`)
	hit := node("step.call", "hit", `{"target":"hooks","action":"request","input":{"method":"POST","path":"/hook?api_key=`+"k-1234"+`","body":{"n":1}}}`)
	reply := node("step.respond", "reply", `{"body":{"status":"=input.status"}}`)
	e.apply(
		model.EdgeConnect{From: send, FromPort: "in", To: hook, ToPort: "out"},
		model.EdgeConnect{From: hit, FromPort: "in", To: send, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: hit, ToPort: "out"},
	)
	e.waitApplied()

	code, body, _ := e.get(e.apps + "/draft/api/go")
	if code != 200 || body != `{"status":202}` {
		t.Fatalf("GET /draft/api/go = %d %q", code, body)
	}
	time.Sleep(50 * time.Millisecond)
	if smtp.Load() != 0 || web.Load() != 0 {
		t.Fatalf("something left the machine: smtp=%d web=%d", smtp.Load(), web.Load())
	}

	base := e.ui.URL + "/api/projects/" + e.app.project + "/environments/draft/captures"
	code, body, _ = e.get(base)
	var list struct {
		Items []struct {
			ID    int64
			Kind  string
			Title string
		}
	}
	if code != 200 || json.Unmarshal([]byte(body), &list) != nil || len(list.Items) != 2 || list.Items[0].Kind != "request" || list.Items[1].Title != "Welcome" {
		t.Fatalf("GET captures = %d %s", code, body)
	}
	code, body, _ = e.get(base + "/" + strconv.FormatInt(list.Items[1].ID, 10))
	if code != 200 || !strings.Contains(body, `"text":"Hello"`) || !strings.Contains(body, `"to":["ann@example.test"]`) {
		t.Fatalf("GET email = %d %s", code, body)
	}
	code, body, _ = e.get(base + "/" + strconv.FormatInt(list.Items[0].ID, 10))
	if code != 200 || strings.Contains(body, "k-1234") || !strings.Contains(body, `"outcome":"captured"`) {
		t.Fatalf("GET request = %d %s", code, body)
	}
}
