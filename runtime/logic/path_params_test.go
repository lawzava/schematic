package logic_test

import (
	"testing"

	"github.com/lawzava/schematic/compile"
)

// Issue #78 oracle: a trigger on GET /orders/{id} answers /orders/42 with
// trigger.params.id == "42", whether Caddy routes by path prefix or by host
// (which drops the environment prefix from the request path).
func TestM42HTTPTriggerPathParameters(t *testing.T) {
	nodes := []compile.Node{
		node("api", "logic", "", "api", `{}`),
		node("one", "trigger.http", "api", "one", `{"method":"GET","path":"/orders/{id}"}`),
		node("get", "step.call", "api", "get", `{"target":"shop","action":"get","table":"orders","input":{"id":"=trigger.params.id"}}`),
		node("reply", "step.respond", "api", "reply", `{"body":{"id":"=trigger.params.id","item":"=input.item","params":"=trigger.params"}}`),
		node("items", "trigger.http", "api", "items", `{"method":"GET","path":"/orders/{order}/items/{n}"}`),
		node("echo", "step.respond", "api", "echo", `{"body":"=trigger.params"}`),
		node("plain", "trigger.http", "api", "plain", `{"method":"GET","path":"/orders"}`),
		node("none", "step.respond", "api", "none", `{"body":"=trigger.params"}`),
	}
	edges := []compile.Edge{
		edge("api-data", "api", "data-api", "data", "data-api", ""),
		flow("f1", "get", "one", "out"),
		flow("f2", "reply", "get", "out"),
		flow("f3", "echo", "items", "out"),
		flow("f4", "none", "plain", "out"),
	}
	r := newRig(t, nodes, edges)
	r.seed(`{"item":"pen","qty":2}`)
	for _, target := range []string{"/draft/api/orders/1", "/api/orders/1", "/draft//api/orders/1"} {
		w := r.do("api/http.one", "GET", target, "")
		if w.Code != 200 {
			t.Fatalf("%s: status %d: %s", target, w.Code, w.Body)
		}
		body := decode(t, w)
		params, _ := body["params"].(map[string]any)
		if body["id"] != "1" || body["item"] != "pen" || len(params) != 1 {
			t.Fatalf("%s: body = %v", target, body)
		}
	}
	w := r.do("api/http.one", "GET", "/draft/api/orders/42", "")
	if w.Code != 500 || decode(t, w)["error"] == nil {
		// Order 42 does not exist: the get step fails, but it ran with id 42.
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	runs := r.exec.Runs("api")
	if len(runs) == 0 || runs[0].Status != "error" {
		t.Fatalf("runs = %+v", runs)
	}
	w = r.do("api/http.items", "GET", "/draft/api/orders/Ab%20c/items/7", "")
	if body := decode(t, w); w.Code != 200 || body["order"] != "Ab c" || body["n"] != "7" || len(body) != 2 {
		t.Fatalf("items: %d %v", w.Code, body)
	}
	// A trigger without parameters gets an empty object, so trigger.params
	// is always there.
	w = r.do("api/http.plain", "GET", "/draft/api/orders", "")
	if body := decode(t, w); w.Code != 200 || len(body) != 0 {
		t.Fatalf("plain: %d %s", w.Code, w.Body)
	}
	// A path Caddy would not route here never reaches the graph with the
	// wrong values.
	for _, target := range []string{"/draft/api/orders/1/extra", "/draft/api/other/1", "/draft/api/orders/1/"} {
		if w := r.do("api/http.one", "GET", target, ""); w.Code != 404 {
			t.Fatalf("%s: status %d: %s", target, w.Code, w.Body)
		}
	}
}
