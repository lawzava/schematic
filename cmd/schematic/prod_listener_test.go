package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/model"
)

func TestProdOnlyListener(t *testing.T) {
	var public string
	e := newDraftEnvWith(t, func(c *config) {
		c.ProdAddr = freePort(t)
		if c.ProdAddr == c.AppsAddr {
			c.ProdAddr = freePort(t)
		}
		public = "http://" + c.ProdAddr
	})
	check := func(url string, want int, text string) {
		t.Helper()
		if code, body, _ := e.get(url); code != want || !strings.Contains(body, text) {
			t.Fatalf("%s = %d %q, want %d containing %q", url, code, body, want, text)
		}
	}
	e.draftApplied()
	check(public+"/prod/web/", 404, "")
	ids := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(e.zipArtifact("first"))},
	).IDs
	web := ids[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: ids[0], ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	e.draftApplied()
	check(e.apps+"/draft/web/", 200, "first")
	check(public+"/draft/web/", 404, "")
	check(public+"/prod/web/", 404, "")
	e.promote()
	check(public+"/prod/web/", 200, "first")
	check(public+"/prod/web/config.json", 200, `"dataApiBase":"/prod/web/data"`)
	check(public+"/prod/web/data/tables/orders", 200, "")
	e.apply(model.NodeConfigure{ID: web, Patch: frontendConfig(e.zipArtifact("second"))})
	e.draftApplied()
	check(e.apps+"/draft/web/", 200, "second")
	check(e.apps+"/prod/web/", 200, "first")
	check(public+"/prod/web/", 200, "first")
	check(e.ui.URL+"/api/health", 200, "ok")
	for _, path := range []string{"/", "/api/health", "/api/ready", "/draft/web/", "/draft/web/config.json", "/draft/web/data/tables/orders"} {
		check(public+path, 404, "")
	}
}
