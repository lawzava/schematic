package logic_test

import (
	"encoding/json"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/logic"
)

// M6 (step targets follow renames): a step.call that stores its target's ID
// reaches that block after the block's slug changed. The compiled step shows
// the current slug; the runtime goes by the ID, so even a target that names
// no block (or another one) does not count while targetId is set.
func TestM6RunAfterRenameReachesTheBlockByID(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("other", "logic", "", "other", `{}`),
		node("run", "trigger.http", "other", "start", `{"method":"POST","path":"/start"}`),
		node("echo", "step.respond", "other", "echo", `{"body":{"ran":"other"}}`),
		// "data" is the shop block, saved when its slug was "store".
		node("load", "step.call", "api", "load", `{"target":"store","targetId":"data","action":"list","table":"orders"}`),
		// The trigger of "other" was "begin" when the step was saved.
		node("call", "step.call", "api", "call", `{"target":"old","targetId":"other","action":"begin","actionId":"run"}`),
		node("reply", "step.respond", "api", "reply", `{"body":{"rows":"=len(steps.load.rows)","other":"=steps.call.ran"}}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"read"}`),
		edge("api-other", "api", "call", "other", "invoke", ""),
		flow("f1", "load", "hook", "out"), flow("f2", "call", "load", "out"), flow("f3", "reply", "call", "out"),
		flow("f4", "echo", "run", "out"),
	}
	r := newRig(t, nodes, edges)
	r.seed(`{"item":"pen","qty":2}`)
	w := r.do("api/http.hook", "POST", "/draft/api/go", "")
	if w.Code != 200 || w.Body.String() != `{"other":"other","rows":1}` {
		t.Fatalf("run = %d %s", w.Code, w.Body)
	}

	// The runtime itself prefers the ID: the target names no block here.
	for i, res := range r.graph.Resources {
		if res.Kind != "logic.step" {
			continue
		}
		var spec map[string]any
		if err := json.Unmarshal(res.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		cfg := spec["config"].(map[string]any)
		switch spec["node"] {
		case "load":
			if cfg["target"] != "shop" {
				t.Fatalf("compiled target = %v, want the current slug", cfg["target"])
			}
			cfg["target"] = "gone"
		case "call":
			if cfg["target"] != "other" || cfg["action"] != "start" {
				t.Fatalf("compiled call = %v, want the current slugs", cfg)
			}
			cfg["target"], cfg["action"] = "gone", "gone"
		}
		b, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		r.graph.Resources[i].Spec = b
	}
	m, err := logic.ParseGraph(r.graph)
	if err != nil {
		t.Fatal(err)
	}
	r.exec.Swap(m)
	if w := r.do("api/http.hook", "POST", "/draft/api/go", ""); w.Code != 200 || w.Body.String() != `{"other":"other","rows":1}` {
		t.Fatalf("run by ID = %d %s", w.Code, w.Body)
	}
}

// M6 (review F3 of the targetId change): a step saved with only targetId
// and actionId reaches that block and that trigger, where its logic block has
// several edges and the callee several triggers (an implicit call would be
// refused, or run another trigger).
func TestM6RunOfAStepWithOnlyIDs(t *testing.T) {
	nodes := []compile.Node{
		node("archive", "data", "", "archive", `{"tables":[{"id":"t-extra","name":"extra","columns":[{"id":"x-id","name":"id","type":"integer","primary":true}]}]}`),
		node("api", "logic", "", "api", `{}`),
		node("hook", "trigger.http", "api", "go", `{"method":"POST","path":"/go"}`),
		node("other", "logic", "", "other", `{}`),
		node("start", "trigger.http", "other", "start", `{"method":"POST","path":"/start"}`),
		node("alt", "trigger.http", "other", "alt", `{"method":"POST","path":"/alt"}`),
		node("say-start", "step.respond", "other", "say-start", `{"body":{"ran":"start"}}`),
		node("say-alt", "step.respond", "other", "say-alt", `{"body":{"ran":"alt"}}`),
		node("load", "step.call", "api", "load", `{"targetId":"archive","action":"list","table":"extra"}`),
		node("call", "step.call", "api", "call", `{"targetId":"other","actionId":"alt"}`),
		node("reply", "step.respond", "api", "reply", `{"body":{"rows":"=len(steps.load.rows)","ran":"=steps.call.ran"}}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", `{"mode":"read"}`),
		edge("api-archive", "api", "data-api", "archive", "data-api", `{"mode":"read"}`),
		edge("api-other", "api", "call", "other", "invoke", ""),
		flow("f1", "load", "hook", "out"), flow("f2", "call", "load", "out"), flow("f3", "reply", "call", "out"),
		flow("f4", "say-start", "start", "out"), flow("f5", "say-alt", "alt", "out"),
	}
	r := newRig(t, nodes, edges)
	if w := r.do("api/http.hook", "POST", "/draft/api/go", ""); w.Code != 200 || w.Body.String() != `{"ran":"alt","rows":0}` {
		t.Fatalf("run = %d %s", w.Code, w.Body)
	}
	for _, res := range r.graph.Resources {
		var spec struct {
			Node   string
			Config map[string]any
		}
		if res.Kind != "logic.step" || json.Unmarshal(res.Spec, &spec) != nil {
			continue
		}
		if spec.Node == "load" && spec.Config["target"] != "archive" || spec.Node == "call" && (spec.Config["target"] != "other" || spec.Config["action"] != "alt") {
			t.Fatalf("compiled %s = %v", spec.Node, spec.Config)
		}
	}
}
