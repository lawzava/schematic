//go:build js

package main

import (
	"encoding/json"
	"net/url"
	"syscall/js"

	"github.com/lawzava/schematic/internal/agentkit"
)

const agentsCSS = `
#sc-agents { width:min(560px,100% - 24px); max-height:calc(100dvh - 24px); line-height:1.45; overflow-wrap:anywhere; overscroll-behavior:contain; }
#sc-agents::backdrop,#sc-account::backdrop { background:rgba(43,43,43,.4); }
#sc-agents h2 { margin:0; }
#sc-agents p { margin:8px 0; }
#sc-agents pre { margin:8px 0; padding:10px; white-space:pre-wrap; user-select:all; background:white; border:1px solid #5b5648; border-radius:8px; font:14px/1.45 ui-monospace,monospace; }
#sc-agents details { border-top:1px solid #5b5648; }
#sc-agents summary, #sc-agents a { padding:12px 0; cursor:pointer; font-weight:600; }
#sc-agents a { display:inline-block; color:#1d4ed8; }
#sc-agents :focus-visible { outline:3px solid #1d4ed8; outline-offset:1px; }
`

func (c *appChrome) mountAgents() js.Value {
	s := c.s
	d := s.el("dialog", "sc-dialog", "id", "sc-agents", "aria-labelledby", "sc-agents-title")
	closeBtn := c.button("sc-agents-close", "Close", func() { d.Call("close") })
	title := s.text("h2", "", "Connect agent", "id", "sc-agents-title")
	status := s.el("div", "", "role", "status")
	body := s.el("div", "")
	appendAll(d, appendAll(s.el("div", "sc-panel-head"), title, closeBtn), status, body)
	document.Get("body").Call("appendChild", d)
	s.listenNow(d, "keydown", func(e js.Value) { e.Call("stopPropagation") })
	s.listen(d, "close", func(js.Value) {
		document.Call("getElementById", "sc-more-toggle").Call("focus")
		c.publishControls()
	})
	var request int
	return c.button("sc-agents-toggle", "Connect agent", func() {
		body.Call("replaceChildren")
		status.Set("textContent", "Checking workspace access...")
		d.Call("showModal")
		request++
		id := request
		origin := global.Get("location").Get("origin").String()
		go func() {
			kit, ok := agentSetup(origin)
			s.loop.post(func() {
				if id != request || !d.Get("open").Bool() {
					return
				}
				if !ok {
					status.Set("textContent", "Could not confirm this workspace. Open the original editor address and try again.")
					return
				}
				status.Set("textContent", "")
				c.renderAgents(body, kit)
				c.publishControls()
			})
		}()
	})
}

func agentSetup(origin string) (agentkit.Kit, bool) {
	code, data, err := fetchJSON("GET", "/api/agents", "")
	var setup agentkit.Setup
	if err != nil || code != 200 || json.Unmarshal([]byte(data), &setup) != nil {
		return agentkit.Kit{}, false
	}
	kit, err := setup.Build(origin)
	return kit, err == nil
}

func (c *appChrome) renderAgents(body js.Value, kit agentkit.Kit) {
	s := c.s
	paragraph := func(text string) js.Value { return s.text("p", "", text) }
	download := func(name, content string) js.Value {
		return s.text("a", "", "Download "+name, "download", name,
			"href", "data:text/plain;charset=utf-8,"+url.PathEscape(content))
	}
	section := func(label string, children ...js.Value) {
		d := appendAll(s.el("details", ""), s.text("summary", "", label))
		appendAll(body, appendAll(d, children...))
	}
	appendAll(body, paragraph("Use Streamable HTTP (MCP) from a trusted client that can reach this editor."),
		s.text("pre", "", kit.Endpoint, "id", "sc-agents-endpoint"),
		paragraph("Ask your workspace operator for a separate MCP token. Set SCHEMATIC_MCP_TOKEN in your client's environment before launch. Keep the token out of files, URLs, logs and chat."),
		paragraph("Agents can read history and edit or delete draft blocks and connections. They cannot publish through MCP."))
	section("Claude Code", paragraph("Merge this into .mcp.json in your trusted project root. Review the server before approving it."),
		s.text("pre", "", kit.Claude), download("schematic.mcp.json", kit.Claude))
	section("Codex CLI", paragraph("Merge this section into ~/.codex/config.toml. Restart the client."),
		s.text("pre", "", kit.Codex), download("schematic.toml", kit.Codex))
	section("Other MCP clients", paragraph("Add an HTTP server named schematic with the endpoint above. Use a client that sends the environment value as a Bearer token in the Authorization header."))
	appendAll(body, paragraph("Try asking: “Read the model and timeline. Describe this draft without changing it.” Then approve a small edit, test it in Apps → Preview and review Publish yourself."),
		download("SKILL.md", agentkit.Skill))
}
