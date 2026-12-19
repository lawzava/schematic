package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpTestTransport struct{}

func (mcpTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Schematic-Session", "wiring-session")
	return http.DefaultTransport.RoundTrip(r)
}

func TestAppMountsMCPOnSharedModel(t *testing.T) {
	a, err := newApp(context.Background(), config{DataDir: t.TempDir()}, "test", nil, defaultRunOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	server := httptest.NewServer(a.handler)
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "wiring-agent", Version: "test"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: mcpTestTransport{}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "add_block_data", Arguments: map[string]any{"baseRevision": 0, "idempotencyKey": "wiring", "args": map[string]any{"slug": "shared"}}})
	if err != nil || result.IsError {
		t.Fatalf("add_data: result=%+v err=%v", result, err)
	}
	snap, err := a.store.Snapshot(context.Background(), a.project)
	if err != nil || len(snap.Nodes) != 1 || snap.Nodes[0].Slug != "shared" {
		t.Fatalf("shared model: %+v %v", snap, err)
	}
	if a.live.Seq() == 0 {
		t.Fatal("MCP write did not publish through Live")
	}
}
