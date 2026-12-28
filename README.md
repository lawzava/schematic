# schematic

Build a poll on the canvas, cast a test vote and publish with an empty
tally. Then fix a typo without losing live votes. The canvas defines the
running service. Blocks hold configuration, intent and notes. Edges grant
access. Edit by hand, with a prompt or through an MCP agent. Review changes
before users see them and see who made each edit in the timeline.

**Status: self-hosted prototype through MVP 5.** One Go process serves
static sites, HTTP handlers, scheduled jobs and application data. It uses
embedded Caddy and separate SQLite files for draft and production. The model
provider is optional and never handles requests from your users.

## Try it without an API key

Use a trusted Linux or macOS computer with Git for the clone, Go 1.27 or
newer and a current browser. You need network access for the clone and
any missing dependencies. Build the editor first. `go install` alone
serves a placeholder instead of the canvas.

**Any user or program on this computer can control the local workspace.**
Never proxy, tunnel or forward the ports. Start from a directory where
`schematic` does not exist. The build creates a private folder outside
the checkout and stops if that folder already exists.

```sh
(
set -e
git clone https://github.com/lawzava/schematic.git
cd schematic
go run gioui.org/cmd/gogio@v0.10.3 -target js -name schematic -ldflags="-s -w" -o webui/dist ./ui
mkdir -m 700 "$HOME/schematic-demo"
go build -trimpath -o "$HOME/schematic-demo/schematic" ./cmd/schematic
cd "$HOME/schematic-demo"
./schematic
)
```

Open the printed editor URL (default `http://localhost:8080/`) if the
browser doesn't open. A fresh, unconfigured installation needs no enrollment.
Stop with Ctrl+C. To reopen `./data`, run `./schematic` from
`$HOME/schematic-demo` again. If port 8080 or 8081 is busy, use:

```sh
cd "$HOME/schematic-demo" &&
./schematic -auth local -data ./data -addr 127.0.0.1:9080 -apps-addr 127.0.0.1:9081
```

For a fresh checkout on localhost, you can skip UI compression. If
`webui/dist` already contains `.br` or `.gz` files, run
`go run ./tools/compress webui/dist` after `gogio` and before `go build`.
Otherwise you may end up with the old UI in the new binary.

The editor build replaces the tracked placeholder. See the
[build notes](docs/install.md#run-the-plain-binary) before committing.
On a shared machine, a container or a VPS, use [passkeys](docs/install.md#builder-access).
No specific hosting platform is required. Only the operator can enable
[OpenAI prompts](docs/install.md#optional-prompts-and-agents) or [MCP](docs/agents.md).

### Publish a poll and check the votes

1. On a blank canvas, choose **Poll · yes or no**, enter “Pizza on Friday?”
   and choose **Create poll**. Open **Apps → Preview** and vote **Yes**.
2. Select **Poll → Page text**. Change the question to “Pizza for lunch on
   Friday?” and choose **Save to Draft**. Reopen Preview. The question
   changed and the Yes vote remains.
3. Choose **Publish**, review the changes and confirm **Publish**. Open
   **Apps → Live**. Both counts start at zero. Vote **No** once.
4. On the canvas, select **Votes**, choose **Live** and `ballots`, then
   **View rows**. Expect one row with `choice` set to `no`. The Yes vote
   stayed in draft.
5. Change only the wording to “Friday lunch: pizza?” and save to draft.
   Check that Preview changed but Live still shows the previous question.
   Review and publish again. Reopen Live. The new wording and the one
   No vote should both be there. A local live link works only on this device.

Prefer a [waitlist](docs/tester-guide.md#try-a-waitlist-or-poll)? Choose
**Waitlist**, enter a heading and choose **Create waitlist**. Submit a test
address in Preview. Check `signups` in **Responses → View rows**, not on
the public page.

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

Code nodes already have the SDK. To use it from another Go module:

```
go get github.com/lawzava/schematic/sdk/schematic@latest
```

Schematic's own code is licensed under Apache-2.0. See `LICENSE` for
the terms and `THIRD_PARTY.md` for exceptions. See `CONTRIBUTING.md`
and `SECURITY.md` in the source tree. The numbered design references
in the code and docs refer to the original prototype notes, which are not
included in this source snapshot.
