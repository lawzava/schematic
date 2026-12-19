package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// M6 end to end (issue #115): over the HTTP API, a change that adds a step
// calling a block its logic block has no edge to is refused with the edge to
// add, and nothing is written. The same step with its edge in one change is
// accepted.
func TestM6StepWithoutEdgeRefusedOverHTTP(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "logic", Slug: "report"},
	)
	data, logic := res.IDs[0], res.IDs[1]
	post := func(key, ops string) (int, string) {
		body := fmt.Sprintf(`{"baseRevision":%d,"idempotencyKey":%q,"actor":{"type":"user","session":"tab"},"ops":[%s]}`, e.head(), key, ops)
		resp, err := http.Post(e.ui.URL+"/api/projects/"+e.app.project+"/changes", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	step := `{"type":"node.add","args":{"kind":"step.call","parent":"` + logic + `","slug":"load","config":{"target":"shop","action":"list","table":"orders"}}}`
	head := e.head()
	code, body := post("no-edge", step)
	if code != http.StatusBadRequest || !strings.Contains(body, `Step \"load\" calls block \"shop\", but logic block \"report\" has no data-api edge to it. Connect report's data-api port to shop's data-api port first (or in the same change).`) {
		t.Fatalf("step without edge = %d %s", code, body)
	}
	if e.head() != head {
		t.Fatal("a refused change was written")
	}
	edge := `{"type":"edge.connect","args":{"from":"` + logic + `","fromPort":"data-api","to":"` + data + `","toPort":"data-api","config":{"tables":["orders"],"mode":"read"}}}`
	if code, body := post("with-edge", step+","+edge); code != http.StatusOK {
		t.Fatalf("step with its edge = %d %s", code, body)
	}
}

// M6 end to end (step targets follow renames): over the HTTP API, a step
// written with target "shop" stores the data block's ID; renaming the block's
// slug keeps the trigger answering through Caddy with the rows, an edit of
// the step after the rename is accepted, and removing the edge the step
// calls through is still refused.
func TestM6StepTargetFollowsRenameOverHTTP(t *testing.T) {
	e := newDraftEnv(t)
	data, api, edge := e.logicBlocks()
	e.waitApplied()
	e.waitFor("the items table", 3*time.Second, func() bool { return len(e.columns("items")) == 2 })
	if _, err := e.draftDB().Exec(`INSERT INTO items (name) VALUES ('pen')`); err != nil {
		t.Fatal(err)
	}
	if code, body := e.postChange("rename", `{"type":"node.rename","args":{"id":"`+data+`","slug":"store"}}`); code != http.StatusOK {
		t.Fatalf("rename = %d %s", code, body)
	}
	e.waitApplied()
	if code, body, _ := e.get(e.apps + "/draft/api/items"); code != 200 || body != `{"names":["pen"]}` {
		t.Fatalf("GET /draft/api/items after the rename = %d %q", code, body)
	}
	var load string
	snap, err := e.app.store.Snapshot(context.Background(), e.app.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		if n.ParentID == api && n.Slug == "load" {
			load = n.ID
			if !strings.Contains(string(n.Config), `"targetId":"`+data+`"`) {
				t.Fatalf("stored step = %s", n.Config)
			}
		}
	}
	// An edit of the call after the rename is checked by ID, and its target
	// takes the new slug.
	if code, body := e.postChange("limit", `{"type":"node.configure","args":{"id":"`+load+`","patch":{"input":{"limit":5}}}}`); code != http.StatusOK {
		t.Fatalf("configure after the rename = %d %s", code, body)
	}
	if code, body := e.postChange("disconnect", `{"type":"edge.disconnect","args":{"id":"`+edge+`"}}`); code != http.StatusBadRequest ||
		!strings.Contains(body, `This change breaks step \"load\" of logic block \"api\"`) {
		t.Fatalf("disconnect = %d %s", code, body)
	}
	e.waitApplied()
	if code, body, _ := e.get(e.apps + "/draft/api/items"); code != 200 || body != `{"names":["pen"]}` {
		t.Fatalf("GET /draft/api/items after the edit = %d %q", code, body)
	}
}

// Issue #126 item 3, end to end: a step that sends through an http-api
// integration is refused over the HTTP API with the action to use, and
// nothing is written. With request it is accepted.
func TestM6StepActionCheckedOverHTTP(t *testing.T) {
	e := newDraftEnv(t)
	res := e.apply(
		model.NodeAdd{Kind: "logic", Slug: "report"},
		model.NodeAdd{Kind: "integration", Slug: "integration", Config: []byte(`{"preset":"http-api","baseURL":"https://api.example.test"}`)},
	)
	logic, integ := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: logic, FromPort: "outbound", To: integ, ToPort: "outbound"})
	step := func(action string) string {
		return `{"type":"node.add","args":{"kind":"step.call","parent":"` + logic + `","slug":"send-report","config":{"target":"integration","action":"` + action + `"}}}`
	}
	head := e.head()
	code, body := e.postChange("send", step("send"))
	if code != http.StatusBadRequest || !strings.Contains(body, `Step \"send-report\" uses action \"send\", but integration \"integration\" is an http-api integration, which supports request. Use request, or set the integration's preset to email.`) {
		t.Fatalf("send on http-api = %d %s", code, body)
	}
	if e.head() != head {
		t.Fatal("a refused change was written")
	}
	if code, body := e.postChange("request", step("request")); code != http.StatusOK {
		t.Fatalf("request = %d %s", code, body)
	}
}
