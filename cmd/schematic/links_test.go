package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

func TestAppLinksSkipCustomDomains(t *testing.T) {
	edge := newEdge()
	edge.graphs["draft"] = compile.ResourceGraph{Resources: []compile.Resource{
		{Kind: "route", Spec: json.RawMessage(`{"domain":"site.example","site":"web/site","pathPrefix":"/draft/web/"}`)},
	}}
	if routes := edge.links(); len(routes) != 0 {
		t.Fatalf("unreachable path links: %v", routes)
	}
}

func TestAppLinks(t *testing.T) {
	e := newDraftEnvWith(t, func(c *config) {
		c.ProdAddr = freePort(t)
		c.AppsURL = "https://apps.example"
		c.ProdURL = "https://live.example"
	})
	res := e.apply(
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("site"))},
		model.NodeAdd{Kind: "logic", Slug: "api"},
	)
	e.apply(
		model.NodeAdd{Parent: res.IDs[1], Kind: "trigger.http", Slug: "item", Config: json.RawMessage(`{"method":"GET","path":"/items/{id}"}`)},
		model.NodeAdd{Parent: res.IDs[1], Kind: "trigger.http", Slug: "list", Config: json.RawMessage(`{"method":"GET","path":"/items"}`)},
	)
	e.draftApplied()
	e.promote()
	var routes []any
	for _, env := range []string{"draft", "prod"} {
		routes = append(routes,
			map[string]any{"env": env, "path": "/" + env + "/api/items", "owner": res.IDs[1], "method": "GET"},
			map[string]any{"env": env, "path": "/" + env + "/web/", "owner": res.IDs[0], "method": "GET"})
	}
	code, out := e.send("GET", e.ui.URL+"/api/links", nil)
	if code != 200 || !reflect.DeepEqual(out, map[string]any{"appsOrigin": "https://apps.example", "prodOrigin": "https://live.example", "routes": routes}) {
		t.Fatalf("links = %d %v", code, out)
	}
	if code, _ := e.do("GET", e.apps+"/api/links", ""); code != 404 {
		t.Fatalf("apps listener links = %d", code)
	}
}

func TestAppLinksDisabled(t *testing.T) {
	e := newDraftEnvWith(t, func(c *config) { c.AppsAddr = "" })
	e.apply(model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("site"))})
	e.draftApplied()
	code, out := e.send("GET", e.ui.URL+"/api/links", nil)
	if code != 200 || !reflect.DeepEqual(out["routes"], []any{}) {
		t.Fatalf("disabled links = %d %v", code, out)
	}
}
