# Security

## Reporting a vulnerability

If GitHub offers **Report a vulnerability** for this repository, use it.
Include the affected version, what happened, how to reproduce it and
who could be affected. Leave out secrets and personal data.

If that option is unavailable, ask the maintainer for a private channel
without sharing any details. Don't post exploit code or reproduction
steps publicly.

## Running Schematic

Local mode trusts every process and user on this machine. Never proxy,
tunnel or forward its ports. Use passkeys on shared computers.
Keep the editor, API and draft preview private. Only route public traffic
to the production-only listener. The builder's passkey doesn't protect
published pages.

Restrict access to the data directory and its backups. They contain
application data, encrypted secrets and the key to read them.

MCP is off by default. Its token grants separate access to the draft.
Signing out or recovering builder access doesn't revoke it. Remove or
rotate the token and restart the server to revoke access.
