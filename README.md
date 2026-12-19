# schematic

Draw a service, change it with a prompt or an MCP agent and review
what will change before users see it. The canvas is the running system's
source of truth. Blocks hold configuration, intent and notes. Edges grant
access. Every edit has an actor and a place in the timeline.

**Status: self-hosted prototype through MVP 5.** One Go process serves
static sites, HTTP handlers, scheduled jobs and application data. It uses
embedded Caddy and separate SQLite files for draft and production. The model
provider is optional and never handles requests from your users.

## Try it without an API key

Start with a small app and test data. From a clean source tree on Linux or
macOS with Go 1.27 or newer, build the editor and server together:

```
go run gioui.org/cmd/gogio@v0.10.3 -target js -name schematic -ldflags="-s -w" -o webui/dist ./ui
go run ./tools/compress webui/dist
go build -trimpath -o schematic ./cmd/schematic
```

The editor build replaces the tracked placeholder. See the
[build notes](docs/install.md#run-the-plain-binary) before committing.
For a container, follow the [installation guide](docs/install.md).
Move the binary into a fresh private folder **outside the checkout**.
From there run:

```
./schematic
```

The editor opens without enrollment on a fresh, unconfigured installation.
If needed, open [the editor](http://localhost:8080/) yourself. Run from
the same folder next time. Your work lives in `./data`. Trust every user
and process on this computer. Never forward the ports.

On a shared machine, a container or a VPS, use [passkeys](docs/install.md#builder-access).
No specific hosting platform is required. Only the operator can enable
[OpenAI prompts](docs/install.md#optional-prompts-and-agents) or [MCP](docs/agents.md).

1. On a blank canvas, enter a question
   and choose **Create poll**, or choose **Waitlist**, enter a heading and
   choose **Create waitlist**.
2. Open **Apps → Preview**. Vote or submit a test signup. Check waitlist
   entries in **Responses → View rows**, not on the public page.
3. Select **Poll** or **Waitlist** to edit the text. Choose **Save to Draft**.
4. Choose **Publish**, review and confirm. **Apps → Live** shows the live
   link. Test rows stay in draft. A local link works only on this device.

Poll visitors vote anonymously. Each submission counts, including repeats
and submissions from other sites. Do not use it for a binding vote.
For a real service, review who may use each route. **Never expose the
editor or the combined apps listener.** Only the optional production
listener is meant for a customer-facing [reverse proxy](docs/install.md#serving-customers).

## Operating limits

Run one active project per installation and one process per data directory.
Upgrades require a stop and restart. This is not a multi-host system or a
managed hosting service. Test the actual workload and practice restoring
backups before depending on it. Rolling back a configuration does not undo
user writes.

Known limitation: the publish plan can describe a new column as empty even
when a default fills it for existing rows. Check the default and test the
change on sample rows before publishing.

## Docs

| File | What it holds |
|---|---|
| [docs/install.md](docs/install.md) | Install, back up, upgrade and restore |
| [docs/tester-guide.md](docs/tester-guide.md) | The week-one story on PC, tablet and phone, the Feedback button, `schematic report`, what not to share |
| [docs/block-catalog-and-model.md](docs/block-catalog-and-model.md) | Block kinds, edges, SQLite model, compiler contract, tests M1 to M13, spike results |
| [docs/agents.md](docs/agents.md) | Let a trusted MCP client edit the draft |
| [deploy/coolify/pilot.md](deploy/coolify/pilot.md) | Run a private pilot on Coolify |

## Local report

`schematic report` prints local usage counts:
promotions, rollbacks and stack upgrades, schema changes (destructive and
not), edits and sessions by surface (canvas, HTTP API, MCP, in-app LLM) and
by actor type with their shares, and first and last activity dates. It holds
counts and dates only: no project, block or table names, intents, notes,
prompts, emails or user, actor or session IDs. It opens the data directory
read-only, works while the server runs, and sends nothing anywhere.

```
./schematic report -data ./data
```

`-data` defaults to `SCHEMATIC_DATA`, then `./data`. `-since` counts only
what was recorded on or after that UTC date. `-json` prints the same numbers
as JSON. The draft records one generation for every apply of a changed
model and one per stack upgrade; the report counts both.

## Source notes

Clone this repository and build from the checkout. The Go module path
`github.com/lawzava/schematic` points to the private development repository.
`go install github.com/lawzava/schematic/cmd/schematic@latest` does not
install this snapshot or build its editor.

Code nodes already have the SDK. To use it from another Go module, import
`github.com/lawzava/schematic/sdk/schematic`. In that module's `go.mod`,
use the absolute path to your checkout:

```go
require github.com/lawzava/schematic v0.0.0
replace github.com/lawzava/schematic => /absolute/path/to/checkout
```

Schematic's own code is licensed under Apache-2.0. See `LICENSE` for
the terms and `THIRD_PARTY.md` for exceptions. See `CONTRIBUTING.md`
and `SECURITY.md` in the source tree. The numbered design references
in the code and docs refer to the original prototype notes, which are not
included in this source snapshot.
