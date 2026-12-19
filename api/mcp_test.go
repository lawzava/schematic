package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpHeaders struct{ session, userAgent string }

func (h mcpHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", h.userAgent)
	if h.session != "" {
		r.Header.Set("X-Schematic-Session", h.session)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func mcpEnv(t *testing.T, registry *kinds.Registry) *env {
	t.Helper()
	return mcpEnvWith(t, registry, model.WithValidator(kinds.NewValidator(registry)))
}

func mcpEnvWith(t *testing.T, registry *kinds.Registry, opts ...model.Option) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir()}
	var err error
	e.store, err = model.Open(filepath.Join(e.dir, "model.db"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	e.live, err = OpenLive(filepath.Join(e.dir, "events.db"), e.store)
	if err != nil {
		e.store.Close()
		t.Fatal(err)
	}
	p, err := e.store.CreateProject(context.Background(), "MCP test")
	if err != nil {
		t.Fatal(err)
	}
	e.project = p.ID
	mux := http.NewServeMux()
	mux.Handle("/mcp", NewMCP(MCPConfig{Model: e.store, Live: e.live, Registry: registry, DefaultProject: e.project}))
	mux.Handle("/", New(Config{Model: e.store, Live: e.live}))
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.stop)
	return e
}

func mcpClient(t *testing.T, e *env, session string) *mcp.ClientSession {
	t.Helper()
	return namedMCPClient(t, e, "test-agent", session)
}

func namedMCPClient(t *testing.T, e *env, name, session string) *mcp.ClientSession {
	t.Helper()
	return configuredMCPClient(t, e, name, mcpHeaders{session: session}, "")
}

func configuredMCPClient(t *testing.T, e *env, name string, headers mcpHeaders, protocol string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	c := mcp.NewClient(&mcp.Implementation{Name: name, Version: "test"}, nil)
	s, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: headers}}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMCPOlderProtocolAttribution(t *testing.T) {
	for _, tc := range []struct{ userAgent, session, wantID, wantSession string }{
		{"older-agent/1.0", "", "older-agent", "mcp:older-agent"},
		{"other-agent/2.0", "separate-session", "other-agent", "separate-session"},
		{"", "", "unknown", "mcp:unknown"},
	} {
		t.Run(tc.wantSession, func(t *testing.T) {
			e := mcpEnv(t, kinds.New())
			c := configuredMCPClient(t, e, "initialize-only-agent", mcpHeaders{session: tc.session, userAgent: tc.userAgent}, "2025-06-18")
			if got := c.InitializeResult().ProtocolVersion; got != "2025-06-18" {
				t.Fatalf("negotiated protocol=%s", got)
			}
			callMCP(t, c, "add_block_data", writeMCP(0, "older", map[string]any{"slug": "older"}), false)
			actor := callMCP(t, c, "read_timeline", map[string]any{}, false)["items"].([]any)[0].(map[string]any)["actor"].(map[string]any)
			if actor["id"] != tc.wantID || actor["session"] != tc.wantSession || actor["type"] != "agent" {
				t.Fatalf("older-protocol actor=%v, want id=%s session=%s", actor, tc.wantID, tc.wantSession)
			}
		})
	}
}

func TestMCPHeaderAttributionValidation(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, clientName, session, userAgent, field string
	}{
		{name: "session too long", session: strings.Repeat("a", 129), field: MCPSessionHeader},
		{name: "session spaces", session: "agent session", field: MCPSessionHeader},
		{name: "session slash", session: "agent/session", field: MCPSessionHeader},
		{name: "session unicode", session: "agent-\u00e9", field: MCPSessionHeader},
		{name: "legacy id too long", protocol: "2025-06-18", userAgent: strings.Repeat("a", 129) + "/1.0", field: "User-Agent"},
		{name: "legacy id invalid", protocol: "2025-06-18", userAgent: "agent$/1.0", field: "User-Agent"},
		{name: "legacy id unicode", protocol: "2025-06-18", userAgent: "agent-\u00e9/1.0", field: "User-Agent"},
		{name: "no client name invalid id", userAgent: "agent$/1.0", field: "User-Agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := mcpEnv(t, kinds.New())
			c := configuredMCPClient(t, e, tc.clientName, mcpHeaders{session: tc.session, userAgent: tc.userAgent}, tc.protocol)
			out := callMCP(t, c, "add_block_data", writeMCP(0, "invalid-attribution", map[string]any{"slug": "data"}), true)
			if out["code"] != "invalid" || !strings.Contains(fmt.Sprint(out["error"]), tc.field) || !strings.Contains(fmt.Sprint(out["error"]), "128") || !strings.Contains(fmt.Sprint(out["fields"]), tc.field) {
				t.Fatalf("header diagnostic=%v", out)
			}
			if e.head() != 0 {
				t.Fatal("invalid attribution changed model")
			}
		})
	}
}

func TestMCPHeaderAttributionBoundaries(t *testing.T) {
	const allowed = "Agent_09.name:session-"
	for _, protocol := range []string{"", "2025-06-18"} {
		t.Run(protocol, func(t *testing.T) {
			e := mcpEnv(t, kinds.New())
			session := allowed + strings.Repeat("s", 128-len(allowed))
			id := allowed + strings.Repeat("i", 128-len(allowed))
			c := configuredMCPClient(t, e, "", mcpHeaders{session: session, userAgent: id + "/1.0"}, protocol)
			callMCP(t, c, "add_block_data", writeMCP(0, "boundary", map[string]any{"slug": "data"}), false)
			actor := callMCP(t, c, "read_timeline", map[string]any{}, false)["items"].([]any)[0].(map[string]any)["actor"].(map[string]any)
			if actor["id"] != id || actor["session"] != session {
				t.Fatalf("attribution truncated: %v", actor)
			}
		})
	}
}

func callMCP(t *testing.T, c *mcp.ClientSession, name string, args any, wantError bool) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if r.IsError != wantError {
		t.Fatalf("%s IsError=%v: %+v", name, r.IsError, r)
	}
	raw, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		t.Fatalf("%s structured result: %s %v", name, raw, err)
	}
	if len(r.Content) == 0 {
		t.Fatalf("%s has no text fallback", name)
	}
	return out
}

func writeMCP(base int64, key string, args any) map[string]any {
	return map[string]any{"baseRevision": base, "idempotencyKey": key, "args": args}
}

func TestMCPEndToEnd(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "agent-session")
	tools, err := c.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	for _, name := range []string{"read_model", "read_timeline", "list_kinds", "add_block_data", "configure_block_data", "rename_block", "remove_block", "connect_data-api", "configure_edge_data-api", "disconnect_edge", "set_intent", "add_note", "resolve_note", "apply_change"} {
		if !slices.Contains(names, name) {
			t.Errorf("missing tool %s: %v", name, names)
		}
	}
	sub := e.subscribe("")
	added := callMCP(t, c, "add_block_data", writeMCP(0, "data", map[string]any{"slug": "records"}), false)
	id := added["ids"].([]any)[0].(string)
	ev := sub.next(time.Second)
	var change changeEvent
	if err := json.Unmarshal([]byte(ev.Data), &change); err != nil {
		t.Fatal(err)
	}
	if change.Actor != (model.Actor{Type: model.ActorAgent, ID: "test-agent", Session: "agent-session"}) {
		t.Fatalf("actor=%+v", change.Actor)
	}
	callMCP(t, c, "set_intent", writeMCP(1, "intent", map[string]any{"id": id, "text": "Keep shared records"}), false)
	note := callMCP(t, c, "add_note", writeMCP(2, "note", map[string]any{"node": id, "body": "Next session: add indexes"}), false)
	snap := callMCP(t, c, "read_model", map[string]any{}, false)
	raw, _ := json.Marshal(snap)
	if !strings.Contains(string(raw), "Keep shared records") || !strings.Contains(string(raw), "Next session: add indexes") {
		t.Fatalf("snapshot=%s", raw)
	}
	conflict := callMCP(t, c, "set_intent", writeMCP(1, "stale", map[string]any{"id": id, "text": "stale"}), true)
	if conflict["code"] != "conflict" || conflict["head"] != float64(2) || !strings.Contains(fmt.Sprint(conflict["fields"]), "/intent") {
		t.Fatalf("conflict=%v", conflict)
	}
	invalid := callMCP(t, c, "configure_block_data", writeMCP(2, "invalid", map[string]any{"id": id, "patch": map[string]any{"tables": "wrong"}}), true)
	if invalid["code"] != "invalid" || !strings.Contains(fmt.Sprint(invalid["fields"]), "/tables") {
		t.Fatalf("validation=%v", invalid)
	}
	spoof := writeMCP(2, "spoof", map[string]any{"id": id, "text": "spoof"})
	spoof["actor"] = map[string]any{"type": "user"}
	callMCP(t, c, "set_intent", spoof, true)
	batch := map[string]any{"baseRevision": 2, "idempotencyKey": "batch-spoof", "actor": map[string]any{"type": "system"}, "ops": []any{map[string]any{"type": "node.setIntent", "args": map[string]any{"id": id, "text": "spoof"}}}}
	callMCP(t, c, "apply_change", batch, true)
	callMCP(t, c, "resolve_note", writeMCP(2, "resolve", map[string]any{"id": note["ids"].([]any)[0]}), false)
	latest := callMCP(t, c, "read_timeline", map[string]any{"limit": 2}, false)
	if len(latest["items"].([]any)) != 2 || latest["items"].([]any)[1].(map[string]any)["type"] != "note.resolve" {
		t.Fatalf("latest=%v", latest)
	}
	after := callMCP(t, c, "read_timeline", map[string]any{"after": 0, "limit": 1}, false)
	if after["more"] != true || after["items"].([]any)[0].(map[string]any)["type"] != "node.add" {
		t.Fatalf("after=%v", after)
	}
	empty := callMCP(t, c, "read_timeline", map[string]any{"after": latest["next"]}, false)
	if len(empty["items"].([]any)) != 0 {
		t.Fatalf("cursor=%v", empty)
	}
}

func TestM11MCPRegistryGeneratesTools(t *testing.T) {
	registry := kinds.New()
	err := registry.Register(kinds.Definition{KindID: "test-memory", KindVersion: 1, Name: "Test memory", KindLayer: kinds.System, Parents: []string{""}, ConfigSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"marker": {Type: "string"}}, Required: []string{"marker"}}})
	if err != nil {
		t.Fatal(err)
	}
	e := mcpEnv(t, registry)
	c := mcpClient(t, e, "registry-session")
	tools, err := c.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name == "add_block_test-memory" {
			found = true
			raw, _ := json.Marshal(tool.InputSchema)
			if !strings.Contains(string(raw), `"marker"`) {
				t.Fatalf("schema=%s", raw)
			}
		}
	}
	if !found {
		t.Fatal("registered kind missing from MCP tools")
	}
	callMCP(t, c, "add_block_test-memory", writeMCP(0, "custom", map[string]any{"slug": "custom", "config": map[string]any{"marker": "present"}}), false)
	listed := callMCP(t, c, "list_kinds", map[string]any{}, false)
	raw, _ := json.Marshal(listed)
	if !strings.Contains(string(raw), "test-memory") {
		t.Fatalf("kinds=%s", raw)
	}
}

func TestMCPMutationsUseRegistryAndSharedOperations(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "mutation-session")
	add := callMCP(t, c, "add_block_data", writeMCP(0, "data", map[string]any{"slug": "records"}), false)
	id := add["ids"].([]any)[0].(string)
	replay := callMCP(t, c, "add_block_data", writeMCP(0, "data", map[string]any{"slug": "records"}), false)
	if replay["replayed"] != true || replay["seq"] != add["seq"] {
		t.Fatalf("replay=%v original=%v", replay, add)
	}
	callMCP(t, c, "configure_block_data", writeMCP(1, "tables", map[string]any{"id": id, "patch": map[string]any{"tables": []any{map[string]any{"id": "table-1", "name": "records"}}}}), false)
	frontend := callMCP(t, c, "add_block_frontend", writeMCP(2, "front", map[string]any{"slug": "web"}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "configure_block_frontend", writeMCP(3, "domain", map[string]any{"id": frontend, "patch": map[string]any{"domain": "example.invalid"}}), false)
	callMCP(t, c, "configure_block_frontend", writeMCP(4, "delete-domain", map[string]any{"id": frontend, "patch": map[string]any{"domain": nil}}), false)
	mismatch := callMCP(t, c, "configure_block_data", writeMCP(5, "wrong-kind", map[string]any{"id": frontend, "patch": map[string]any{}}), true)
	if mismatch["code"] != "invalid" {
		t.Fatalf("kind mismatch=%v", mismatch)
	}
	edge := callMCP(t, c, "connect_data-api", writeMCP(5, "edge", map[string]any{"from": frontend, "fromPort": "data-api", "to": id, "toPort": "data-api", "config": map[string]any{"tables": []string{"records"}, "mode": "read"}}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "configure_edge_data-api", writeMCP(6, "edge-config", map[string]any{"id": edge, "patch": map[string]any{"mode": "readwrite"}}), false)
	callMCP(t, c, "configure_edge_identity", writeMCP(7, "wrong-capability", map[string]any{"id": edge, "patch": map[string]any{}}), true)
	callMCP(t, c, "rename_block", writeMCP(7, "rename", map[string]any{"id": id, "slug": "saved"}), false)
	callMCP(t, c, "disconnect_edge", writeMCP(8, "disconnect", map[string]any{"id": edge}), false)
	batch := map[string]any{"baseRevision": 9, "idempotencyKey": "raw", "ops": []any{
		map[string]any{"type": "node.setIntent", "args": map[string]any{"id": id, "text": "Shared memory"}},
		map[string]any{"type": "note.add", "args": map[string]any{"node": id, "body": "Batch note"}},
	}}
	callMCP(t, c, "apply_change", batch, false)
	callMCP(t, c, "remove_block", writeMCP(10, "remove", map[string]any{"id": frontend}), false)
	snap := callMCP(t, c, "read_model", map[string]any{}, false)
	if len(snap["nodes"].([]any)) != 1 || len(snap["edges"].([]any)) != 0 {
		t.Fatalf("final snapshot=%v", snap)
	}
}

func TestMCPSchemaErrorsAreStructuredAndCannotSpoofActors(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "validation-session")
	for _, actor := range []string{"user", "llm", "system", "agent"} {
		input := writeMCP(0, "spoof-"+actor, map[string]any{"slug": "spoof"})
		input["actor"] = map[string]any{"type": actor, "id": "spoof", "session": "spoof"}
		err := callMCP(t, c, "add_block_data", input, true)
		if err["code"] != "invalid" || !strings.Contains(fmt.Sprint(err["fields"]), "/actor") {
			t.Fatalf("actor error=%v", err)
		}
		batch := map[string]any{"baseRevision": 0, "idempotencyKey": "spoof-batch-" + actor, "actor": input["actor"], "ops": []any{map[string]any{"type": "node.add", "args": map[string]any{"kind": "data", "slug": "spoof"}}}}
		callMCP(t, c, "apply_change", batch, true)
	}
	missingBase := map[string]any{"idempotencyKey": "missing", "args": map[string]any{"slug": "missing"}}
	err := callMCP(t, c, "add_block_data", missingBase, true)
	if !strings.Contains(fmt.Sprint(err["fields"]), "/baseRevision") {
		t.Fatalf("missing revision=%v", err)
	}
	nested := writeMCP(0, "nested-actor", map[string]any{"slug": "spoof", "actor": map[string]any{"type": "user"}})
	callMCP(t, c, "add_block_data", nested, true)
	callMCP(t, c, "read_timeline", map[string]any{"limit": 0}, true)
	callMCP(t, c, "read_timeline", map[string]any{"after": -1}, true)
	callMCP(t, c, "read_model", map[string]any{"project": "missing"}, true)
	if e.head() != 0 {
		t.Fatal("rejected input changed model")
	}
}

func TestM11MCPRegistrySchemaReferences(t *testing.T) {
	registry := kinds.New()
	err := registry.Register(kinds.Definition{KindID: "test-ref", KindVersion: 1, Name: "Test reference", KindLayer: kinds.System, Parents: []string{""}, ConfigSchema: &jsonschema.Schema{Type: "object", Defs: map[string]*jsonschema.Schema{"marker": {Type: "string"}}, Properties: map[string]*jsonschema.Schema{"marker": {Ref: "#/$defs/marker"}}, Required: []string{"marker"}}})
	if err != nil {
		t.Fatal(err)
	}
	e := mcpEnv(t, registry)
	c := mcpClient(t, e, "reference-session")
	callMCP(t, c, "add_block_test-ref", writeMCP(0, "ref", map[string]any{"slug": "ref", "config": map[string]any{"marker": "valid"}}), false)
}

func TestM11MCPConfigureReferenceIsMergePatch(t *testing.T) {
	registry := kinds.New()
	err := registry.Register(kinds.Definition{KindID: "test-patch", KindVersion: 1, Name: "Test patch", KindLayer: kinds.System, Parents: []string{""}, ConfigSchema: &jsonschema.Schema{Type: "object", Defs: map[string]*jsonschema.Schema{"pair": {Type: "object", Properties: map[string]*jsonschema.Schema{"a": {Type: "string"}, "b": {Type: "string"}}, Required: []string{"a", "b"}}}, Properties: map[string]*jsonschema.Schema{"pair": {Ref: "#/$defs/pair"}}}})
	if err != nil {
		t.Fatal(err)
	}
	e := mcpEnv(t, registry)
	c := mcpClient(t, e, "patch-session")
	id := callMCP(t, c, "add_block_test-patch", writeMCP(0, "pair", map[string]any{"slug": "pair", "config": map[string]any{"pair": map[string]any{"a": "one", "b": "two"}}}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "configure_block_test-patch", writeMCP(1, "patch", map[string]any{"id": id, "patch": map[string]any{"pair": map[string]any{"a": "changed"}}}), false)
}

func TestMCPSessionAttributionAndRequiredMetadata(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	first := mcpClient(t, e, "session-one")
	second := mcpClient(t, e, "session-two")
	callMCP(t, first, "add_block_data", writeMCP(0, "one", map[string]any{"slug": "one"}), false)
	callMCP(t, second, "add_block_data", writeMCP(1, "two", map[string]any{"slug": "two"}), false)
	timeline := callMCP(t, first, "read_timeline", map[string]any{}, false)["items"].([]any)
	for i, want := range []string{"session-one", "session-two"} {
		actor := timeline[i].(map[string]any)["actor"].(map[string]any)
		if actor["session"] != want || actor["id"] != "test-agent" || actor["type"] != "agent" {
			t.Fatalf("actor=%v", actor)
		}
	}
	if e.head() != 2 {
		t.Fatal("attributed writes did not change model")
	}
}

func TestMCPSessionDefaultsToClientName(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	first := namedMCPClient(t, e, "first-agent", "")
	second := namedMCPClient(t, e, "second-agent", "")
	callMCP(t, first, "add_block_data", writeMCP(0, "one", map[string]any{"slug": "one"}), false)
	callMCP(t, second, "add_block_data", writeMCP(1, "two", map[string]any{"slug": "two"}), false)
	timeline := callMCP(t, first, "read_timeline", map[string]any{}, false)["items"].([]any)
	if len(timeline) != 2 {
		t.Fatalf("timeline=%v", timeline)
	}
	for i, name := range []string{"first-agent", "second-agent"} {
		actor := timeline[i].(map[string]any)["actor"].(map[string]any)
		if actor["session"] != "mcp:"+name || actor["id"] != name || actor["type"] != "agent" {
			t.Fatalf("actor=%v", actor)
		}
	}
}

func TestMCPSessionHeaderOverridesDefault(t *testing.T) {
	for _, name := range []string{"named-agent", ""} {
		t.Run(name, func(t *testing.T) {
			e := mcpEnv(t, kinds.New())
			c := namedMCPClient(t, e, name, "explicit-session")
			callMCP(t, c, "add_block_data", writeMCP(0, "one", map[string]any{"slug": "one"}), false)
			actor := callMCP(t, c, "read_timeline", map[string]any{}, false)["items"].([]any)[0].(map[string]any)["actor"].(map[string]any)
			if actor["session"] != "explicit-session" || actor["type"] != "agent" {
				t.Fatalf("actor=%v", actor)
			}
		})
	}
}

func TestMCPSessionDefaultsToUnknownWithoutClientName(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := namedMCPClient(t, e, "", "")
	callMCP(t, c, "add_block_data", writeMCP(0, "one", map[string]any{"slug": "one"}), false)
	actor := callMCP(t, c, "read_timeline", map[string]any{}, false)["items"].([]any)[0].(map[string]any)["actor"].(map[string]any)
	if actor["session"] != "mcp:unknown" || actor["type"] != "agent" {
		t.Fatalf("actor=%v", actor)
	}
}

func TestMCPConfigureReplayAfterTargetRemoval(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "replay-session")
	id := callMCP(t, c, "add_block_data", writeMCP(0, "data", map[string]any{"slug": "data"}), false)["ids"].([]any)[0].(string)
	input := writeMCP(1, "configured", map[string]any{"id": id, "patch": map[string]any{}})
	original := callMCP(t, c, "configure_block_data", input, false)
	callMCP(t, c, "remove_block", writeMCP(2, "remove", map[string]any{"id": id}), false)
	replay := callMCP(t, c, "configure_block_data", input, false)
	if replay["replayed"] != true || replay["changeId"] != original["changeId"] {
		t.Fatalf("replay=%v original=%v", replay, original)
	}
}

func TestMCPBoundedHistoryReads(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "bounded-session")
	id := callMCP(t, c, "add_block_data", writeMCP(0, "ancient", map[string]any{"slug": "data"}), false)["ids"].([]any)[0].(string)
	input := writeMCP(1, "configured", map[string]any{"id": id, "patch": map[string]any{}})
	original := callMCP(t, c, "configure_block_data", input, false)
	callMCP(t, c, "remove_block", writeMCP(2, "removed", map[string]any{"id": id}), false)
	// An unreadable, unrelated old row makes an accidental full-history read
	// fail deterministically, without relying on timing or a large fixture.
	db, err := sql.Open("sqlite", filepath.Join(e.dir, "model.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`UPDATE op SET base_revision = 'unreadable' WHERE idempotency_key = 'ancient'`); err != nil {
		t.Fatal(err)
	}
	t.Run("latest timeline", func(t *testing.T) {
		out := callMCP(t, c, "read_timeline", map[string]any{"limit": 1}, false)
		items := out["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["type"] != "node.remove" || out["more"] != false || out["next"] != items[0].(map[string]any)["id"] {
			t.Fatalf("latest timeline=%v", out)
		}
	})
	t.Run("idempotency lookup", func(t *testing.T) {
		a := &mcpAPI{cfg: MCPConfig{Model: e.store, DefaultProject: e.project}}
		for _, tc := range []struct {
			key  string
			want bool
		}{{"configured", true}, {"missing", false}} {
			seen, err := a.hasIdempotencyKey(context.Background(), mcpInput{IdempotencyKey: tc.key})
			if err != nil || seen != tc.want {
				t.Fatalf("lookup %s=%v want=%v err=%v", tc.key, seen, tc.want, err)
			}
		}
		replay := callMCP(t, c, "configure_block_data", input, false)
		if replay["replayed"] != true || replay["changeId"] != original["changeId"] {
			t.Fatalf("bounded replay=%v original=%v", replay, original)
		}
		missing := callMCP(t, c, "configure_block_data", writeMCP(3, "missing", map[string]any{"id": id, "patch": map[string]any{}}), true)
		if missing["code"] != "not_found" {
			t.Fatalf("missing target=%v", missing)
		}
	})
}

func TestMCPReadToolsAcceptOmittedArguments(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "read-session")
	for _, name := range []string{"read_model", "read_timeline", "list_kinds"} {
		result, err := c.CallTool(context.Background(), &mcp.CallToolParams{Name: name})
		if err != nil || result.IsError {
			t.Fatalf("%s without arguments: result=%+v err=%v", name, result, err)
		}
	}
}

func TestMCPConfigureStaleDeletedTargetReturnsConflict(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "conflict-session")
	id := callMCP(t, c, "add_block_data", writeMCP(0, "data", map[string]any{"slug": "data"}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "remove_block", writeMCP(1, "remove", map[string]any{"id": id}), false)
	result := callMCP(t, c, "configure_block_data", writeMCP(1, "stale-deleted", map[string]any{"id": id, "patch": map[string]any{"tables": []any{}}}), true)
	if result["code"] != "conflict" {
		t.Fatalf("stale target=%v", result)
	}
}

func TestM11MCPKindNamesCannotReplaceMemoryTools(t *testing.T) {
	registry := kinds.New()
	for _, id := range []string{"note", "edge_identity"} {
		err := registry.Register(kinds.Definition{KindID: id, KindVersion: 1, Name: "Test kind", KindLayer: kinds.System, Parents: []string{""}, ConfigSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"marker": {Type: "string"}}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	e := mcpEnv(t, registry)
	c := mcpClient(t, e, "collision-session")
	tools, err := c.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, name := range []string{"add_block_note", "configure_block_edge_identity", "add_note", "configure_edge_identity"} {
		if !names[name] {
			t.Errorf("missing distinct tool %s", name)
		}
	}
	if t.Failed() {
		return
	}
	id := callMCP(t, c, "add_block_note", writeMCP(0, "kind-note", map[string]any{"slug": "kind-note", "config": map[string]any{"marker": "kept"}}), false)["ids"].([]any)[0].(string)
	callMCP(t, c, "add_note", writeMCP(1, "memory-note", map[string]any{"node": id, "body": "Both tools remain available"}), false)
}

func TestMCPRawBatchAcceptsConfigAndPresentationOperations(t *testing.T) {
	e := mcpEnv(t, kinds.New())
	c := mcpClient(t, e, "raw-session")
	data, front := "00000000000000000000000001", "00000000000000000000000002"
	batch := map[string]any{"baseRevision": 0, "idempotencyKey": "raw-config", "ops": []any{
		map[string]any{"type": "node.add", "args": map[string]any{"id": data, "kind": "data", "kindVersion": 1, "slug": "data"}},
		map[string]any{"type": "node.add", "args": map[string]any{"id": front, "kind": "frontend", "kindVersion": 1, "slug": "web"}},
		map[string]any{"type": "edge.connect", "args": map[string]any{"from": front, "fromPort": "data-api", "to": data, "toPort": "data-api", "config": map[string]any{}}},
		map[string]any{"type": "node.configure", "args": map[string]any{"id": data, "patch": map[string]any{"tables": []any{}}}},
		map[string]any{"type": "layout.set", "args": map[string]any{"node": data, "x": 1, "y": 2, "w": 100, "h": 80}},
		map[string]any{"type": "ink.add", "args": map[string]any{"strokes": []any{map[string]any{"x": 1, "y": 2}}}},
	}}
	first := callMCP(t, c, "apply_change", batch, false)
	replay := callMCP(t, c, "apply_change", batch, false)
	if replay["replayed"] != true || replay["changeId"] != first["changeId"] {
		t.Fatalf("raw replay=%v", replay)
	}
	callMCP(t, c, "apply_change", map[string]any{"baseRevision": 1, "idempotencyKey": "raw-edge-patch", "ops": []any{map[string]any{"type": "edge.configure", "args": map[string]any{"id": first["ids"].([]any)[2], "patch": map[string]any{"mode": "read"}}}}}, false)
	var snapshot snapshotView
	// data keeps its explicit layout over cell 0; the store places web in
	// the first free grid cell, cell 1 (issue #103; the two-column grid of
	// issue #125 puts it at x 312).
	if status := e.get("/snapshot", &snapshot); status != 200 || len(snapshot.Nodes) != 2 || len(snapshot.Edges) != 1 || len(snapshot.Layout) != 2 || len(snapshot.Ink) != 1 ||
		snapshot.Layout[0].X != 1 || snapshot.Layout[1].NodeID != front || snapshot.Layout[1].X != 312 {
		t.Fatalf("raw snapshot=%+v status=%d", snapshot, status)
	}
}
