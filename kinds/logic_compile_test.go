package kinds_test

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
)

func logicSnapshot() compile.Snapshot {
	n := func(id, kind, parent, slug, cfg string) compile.Node {
		return compile.Node{ID: id, Kind: kind, KindVersion: 1, ParentID: parent, Slug: slug, Config: json.RawMessage(cfg)}
	}
	e := func(id, from, fromPort, to, toPort string) compile.Edge {
		return compile.Edge{ID: id, FromNode: from, FromPort: fromPort, ToNode: to, ToPort: toPort, Config: json.RawMessage(`{}`)}
	}
	return compile.Snapshot{ProjectID: "p", Registry: kinds.New(), Nodes: []compile.Node{
		n("data", "data", "", "shop", `{"tables":[{"id":"t1","name":"orders","columns":[{"id":"c1","name":"id","type":"text","primary":true}]}]}`),
		n("api", "logic", "", "api", `{"retries":2,"timeoutSeconds":5}`),
		n("hook", "trigger.http", "api", "list", `{"method":"GET","path":"/orders"}`),
		n("evt", "trigger.event", "api", "created", `{"event":"orders.created","source":"data"}`),
		n("cond", "step.condition", "api", "check", `{"expression":"input.query.all == \"1\""}`),
		n("call", "step.call", "api", "fetch", `{"target":"shop","action":"list","table":"orders"}`),
		n("reply", "step.respond", "api", "reply", `{"status":201,"headers":{"X-Total":"=len(input.rows)"}}`),
	}, Edges: []compile.Edge{
		e("api-data", "api", "data-api", "data", "data-api"),
		e("api-events", "api", "events", "data", "events"),
		e("f1", "cond", "in", "hook", "out"),
		e("f2", "call", "in", "cond", "true"),
		e("f3", "reply", "in", "call", "out"),
	}}
}

// M4.2: a logic block compiles to a graph resource (block settings and the
// blocks it may call), one resource per step with its incoming flow edges, and
// an event trigger resource.
func TestM42LogicCompilesGraphResources(t *testing.T) {
	g, problems := compile.Compile(logicSnapshot(), compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	byKey := map[string]compile.Resource{}
	for _, r := range g.Resources {
		byKey[r.Key] = r
	}
	want := map[string]string{
		"api/graph": "logic.graph", "api/step.cond": "logic.step", "api/step.call": "logic.step",
		"api/step.reply": "logic.step", "api/event.evt": "event.trigger", "api/http.hook": "route",
	}
	for key, kind := range want {
		if byKey[key].Kind != kind {
			t.Errorf("%s kind = %q, want %q (have %v)", key, byKey[key].Kind, kind, keys(byKey))
		}
	}
	var graph struct {
		Logic          string `json:"logic"`
		Retries        int    `json:"retries"`
		TimeoutSeconds int    `json:"timeoutSeconds"`
		Links          []struct{ Edge, Port, Target, Slug, Kind string }
	}
	if err := json.Unmarshal(byKey["api/graph"].Spec, &graph); err != nil {
		t.Fatal(err)
	}
	if graph.Logic != "api" || graph.Retries != 2 || graph.TimeoutSeconds != 5 || len(graph.Links) != 1 ||
		graph.Links[0].Port != "data-api" || graph.Links[0].Target != "data" || graph.Links[0].Slug != "shop" || graph.Links[0].Kind != "data" {
		t.Fatalf("graph = %+v", graph)
	}
	var step struct {
		Logic, Node, Slug, Kind string
		From                    []struct{ Node, Port string }
		Config                  map[string]any
	}
	if err := json.Unmarshal(byKey["api/step.call"].Spec, &step); err != nil {
		t.Fatal(err)
	}
	if step.Logic != "api" || step.Node != "call" || step.Kind != "step.call" || len(step.From) != 1 || step.From[0].Node != "cond" || step.From[0].Port != "true" || step.Config["table"] != "orders" {
		t.Fatalf("step = %+v", step)
	}
	var evt struct{ Logic, Trigger, Event, Source string }
	if err := json.Unmarshal(byKey["api/event.evt"].Spec, &evt); err != nil {
		t.Fatal(err)
	}
	if evt.Logic != "api" || evt.Trigger != "evt" || evt.Event != "orders.created" || evt.Source != "data" {
		t.Fatalf("event = %+v", evt)
	}
}

func keys[V any](m map[string]V) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}
