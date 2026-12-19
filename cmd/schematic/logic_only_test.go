package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

const vaultTable = `{"id":"t-vault","name":"vault","columns":[{"id":"c-id","name":"id","type":"integer","primary":true},{"id":"c-val","name":"val","type":"text"}],"access":{"read":"logic-only","write":"logic-only"}}`

// Issue #75 oracle, end to end (M6): a logic block with an edge reads and
// writes a logic-only table through step.call, served through Caddy. A
// frontend with an edge to the same table gets 403 from the Data API, also
// when it sends the logic block's ID or any other trusted header.
func TestM6LogicOnlyTableReachableOnlyThroughLogic(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>vault</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(vaultTable)},
		model.NodeAdd{Kind: "logic", Slug: "api"},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	data, api, web := res.IDs[0], res.IDs[1], res.IDs[2]
	// The edge comes first: a step that calls a block without one is refused (M6).
	e.apply(model.EdgeConnect{From: api, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	node := func(kind, slug, cfg string) string {
		return e.apply(model.NodeAdd{Kind: kind, Parent: api, Slug: slug, Config: json.RawMessage(cfg)}).IDs[0]
	}
	put := node("trigger.http", "put", `{"method":"POST","path":"/put"}`)
	save := node("step.call", "save", `{"target":"shop","action":"create","table":"vault","input":{"values":{"val":"=trigger.body.val"}}}`)
	load := node("step.call", "load", `{"target":"shop","action":"list","table":"vault"}`)
	reply := node("step.respond", "reply", `{"body":{"vals":"=map(input.rows, #.val)"}}`)
	e.apply(
		model.EdgeConnect{From: save, FromPort: "in", To: put, ToPort: "out"},
		model.EdgeConnect{From: load, FromPort: "in", To: save, ToPort: "out"},
		model.EdgeConnect{From: reply, FromPort: "in", To: load, ToPort: "out"},
		model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)},
	)
	e.waitApplied()

	code, body := e.post(e.apps+"/draft/api/put", `{"val":"s1"}`)
	if code != 200 || body != `{"vals":["s1"]}` {
		t.Fatalf("logic write and read = %d %q", code, body)
	}

	forged := []string{"X-Schematic-Consumer", api, "X-Schematic-Environment", "draft", "X-Schematic-Route", "api/http." + put}
	for _, h := range [][]string{nil, forged} {
		code, body, _ := e.get(e.apps+"/draft/web/data/tables/vault", h...)
		if code != 403 || !strings.Contains(body, "logic-only") {
			t.Fatalf("frontend read (headers %v) = %d %s", h, code, body)
		}
		b := newBrowser(t)
		code, body, _ = b.do("POST", e.apps+"/draft/web/data/tables/vault", `{"val":"x"}`, append([]string{"Origin", e.apps}, h...)...)
		if code != 403 || !strings.Contains(body, "logic-only") {
			t.Fatalf("frontend write (headers %v) = %d %s", h, code, body)
		}
	}
	// No other path on the apps listener reaches the table either.
	if code, body, _ := e.get(e.apps+"/draft/data/tables/vault", forged...); code < 400 {
		t.Fatalf("shared Data API path = %d %s", code, body)
	}
}
