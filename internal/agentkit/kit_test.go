package agentkit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentTemplates(t *testing.T) {
	const origin = "https://editor.invalid:8181"
	for _, mode := range []string{"local", "hosted"} {
		setup := Setup{Mode: mode}
		if mode == "hosted" {
			setup.Origin = origin
		}
		kit, err := setup.Build(origin)
		if err != nil || kit.Endpoint != origin+"/mcp" {
			t.Fatalf("%s: endpoint %q, err %v", mode, kit.Endpoint, err)
		}
		var config struct {
			MCPServers map[string]struct {
				Type, URL string
				Headers   map[string]string
			}
		}
		if err := json.Unmarshal([]byte(kit.Claude), &config); err != nil {
			t.Fatal(err)
		}
		server := config.MCPServers["schematic"]
		want := "[mcp_servers.schematic]\nurl = \"" + origin + "/mcp\"\n"
		want += "bearer_token_env_var = \"SCHEMATIC_MCP_TOKEN\"\n"
		if len(server.Headers) != 1 || server.Headers["Authorization"] != "Bearer ${SCHEMATIC_MCP_TOKEN}" {
			t.Fatal("expected independent environment reference")
		}
		if server.Type != "http" || server.URL != kit.Endpoint || kit.Codex != want {
			t.Fatalf("unexpected templates for %s", mode)
		}
		for _, r := range kit.Claude + kit.Codex + Skill {
			if r != '\n' && (r < 32 || r > 126) {
				t.Fatalf("unexpected character %q", r)
			}
		}
	}
	for _, term := range []string{"read_model", "read_timeline", "scope", "baseRevision", "idempotencyKey"} {
		if !strings.Contains(Skill, term) {
			t.Errorf("guide missing %s", term)
		}
	}
}

func TestRejectUnexpectedOriginOrMode(t *testing.T) {
	for _, origin := range []string{"https://user@editor.invalid", "https://editor.invalid/path", "http://editor.invalid?query", "https://editor.invalid#fragment", "file:///test", "http://bad\nhost", "https://${OTHER}"} {
		if _, err := (Setup{Mode: "local"}).Build(origin); err == nil {
			t.Errorf("accepted %q", origin)
		}
	}
	for _, setup := range []Setup{{}, {Mode: "invite"}, {Mode: "hosted", Origin: "http://other.invalid"}} {
		if _, err := setup.Build("http://editor.invalid"); err == nil {
			t.Error("accepted unknown mode or mismatched editor origin")
		}
	}
}
