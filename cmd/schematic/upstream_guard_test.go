package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/model"
)

// Issue #67 oracle: a direct request to the internal listeners, without the
// Caddy path, is refused, whatever X-Schematic-* headers it forges; requests
// through Caddy still work, and a client cannot forge or strip the key Caddy
// adds.
func TestM26DataAPIRefusesRequestsThatSkipCaddy(t *testing.T) {
	e := newDraftEnv(t)
	art := e.zipArtifact("<h1>shop</h1>")
	res := e.apply(
		model.NodeAdd{Kind: "data", Slug: "shop", Config: tablesConfig(ordersTable)},
		model.NodeAdd{Kind: "frontend", Slug: "web", Config: frontendConfig(art)},
	)
	data, web := res.IDs[0], res.IDs[1]
	e.apply(model.EdgeConnect{From: web, FromPort: "data-api", To: data, ToPort: "data-api", Config: json.RawMessage(`{"mode":"readwrite"}`)})
	e.waitFor("applied", 5*time.Second, func() bool {
		st := e.app.draft.loop.Status()
		return st.State == "applied" && st.Revision == 2
	})

	// Through Caddy: the connected frontend reads its table.
	if code, body, _ := e.get(e.apps + "/draft/web/data/tables/orders"); code != 200 {
		t.Fatalf("through Caddy: Data API = %d %q, want 200", code, body)
	}
	// A client-supplied key, or an attempt to strip Caddy's, changes nothing.
	if code, body, _ := e.get(e.apps+"/draft/web/data/tables/orders",
		"X-Schematic-Upstream-Key", "guess", "Connection", "X-Schematic-Upstream-Key"); code != 200 {
		t.Fatalf("through Caddy with a forged key: Data API = %d %q, want 200", code, body)
	}

	forged := []string{
		"X-Schematic-Environment", "draft",
		"X-Schematic-Consumer", web,
		"X-Schematic-Route", "web/route/data-api",
		"X-Schematic-Upstream-Key", "guess",
	}
	for name, url := range map[string]string{
		"Data API":     "http://" + e.app.draft.opts.Upstream + "/tables/orders",
		"HTTP trigger": "http://" + e.app.draft.opts.Upstream + "/draft/api/items",
		"auth":         "http://" + e.app.draft.opts.AuthUpstream + "/me",
	} {
		for _, hdr := range [][]string{forged, nil} {
			code, body, _ := e.get(url, hdr...)
			if code != 403 || strings.TrimSpace(body) != "forbidden" {
				t.Fatalf("direct %s request (forged headers: %v) = %d %q, want 403 forbidden", name, hdr != nil, code, body)
			}
		}
	}
}
