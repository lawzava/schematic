# Connect an agent to a draft

In the editor, choose **More > Connect agent**. Check the workspace before
sharing access. The endpoint is the editor origin plus `/mcp`, not Preview
or Live. Use a trusted Streamable HTTP MCP client on the same private
network. A local loopback address works only on the editor machine.

MCP is off by default, even locally. The operator can set a unique random
`SCHEMATIC_MCP_TOKEN` in the workspace server environment and restart.
Supply that value separately to the trusted client's private environment
under the same name. The client sends it as a Bearer token on each request.
Use HTTPS outside loopback. Never put the value in a URL, config, shell
history, chat or log. Remove or rotate it and restart to revoke access.
Passkeys, sign-out and builder recovery do not control this token.

Expand **Claude Code** and merge the JSON into the trusted project's
`.mcp.json`, or **Codex CLI** and merge the TOML into `~/.codex/config.toml`.
Do not overwrite existing servers. Review the endpoint, restart the client
and approve only the intended workspace. These are templates, not an
installation or a client compatibility test. Check that your version
supports HTTP and environment references. If not, stop rather than
hard-code the token.

Download **SKILL.md** for reusable instructions. Ask the agent to read
`read_model` and `read_timeline` and describe the draft without edits.
Confirm the project and scope before allowing writes. The guide is not an
access control: MCP can remove blocks and connections, add notes and
resolve them.
Check the Timeline, test the draft in **Apps > Preview**, then review
**Publish** yourself. MCP has no publish tool.

[In-app prompts](install.md#optional-prompts-and-agents) use the operator's
OpenAI configuration, not the agent token. Builders supply no API key.
