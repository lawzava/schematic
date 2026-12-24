# Sketch to prod: block catalog and canvas data model

Status: design draft v3, 2026-11-01. Proposed by the lead unless a decision
number is cited. Nothing here is implemented. Decisions #1 to #39 refer to
concept.md.

## 1. Intent and scope

Define what a user can place on the canvas in v1, how blocks connect, and how
SQLite stores the model so that the compiler, reconciler, snapshots, MCP, and
UI all work from one source.

In scope: block kinds, ports and edges, block internals, provenance of
choices, operations, revisions and generations, environments, the SQLite
schema, the text snapshot layout, and the compiler contract.

The canvas contract is summarized in section 9.2. Stack choices are in
stack.md. Full multi-user collaboration and LLM interpretation of pen ink
remain later work; shared human/agent edits and pen annotations are MVP 1.

## 2. The three layers

The concept says "blocks expand into lower layers". Two different things hide
in that sentence, and the model separates them:

| Layer | Contains | Who writes it | Stored? |
|---|---|---|---|
| L0 System | Blocks and edges between blocks | User, agent, LLM | Yes |
| L1 Content | What is inside a block: tables, buckets, auth providers, logic graph nodes, frontend source | User, agent, LLM | Yes |
| L2 Resources | What the compiler produces: SQLite tables and migrations, static artifacts, routes, in-process access policies, schedule registrations | Compiler only | No. Computed. User overrides are stored |

L0 and L1 are design content. The user owns them, even when the LLM wrote
the first version. L2 is derived infrastructure. "Go one layer deeper" means
opening L1 to edit content, or opening L2 to inspect resources and set
overrides.

### Decision A: L2 is computed, not materialized

Two sketches were compared.

- **A1, materialize L2.** On expand, the compiler writes resource nodes into
  SQLite, and the user edits them directly.
- **A2, compute L2 and store overrides.** The compiler always produces L2 from
  L0 + L1. A user change to L2 is stored as an override keyed by a stable
  resource key. NixOS modules work this way.

**Recommendation: A2.** A1 gives two owners for the same state: the compiler
regenerates resources, and the user edits them. That copy drifts. A2 keeps one
owner (the compiler) and one small, explicit list of user deviations.

Tradeoff: resource keys must stay stable across compiler versions. When a
compiler change removes a key, its override becomes orphaned. Validation then
reports the orphan instead of dropping it silently.

## 3. Block catalog (v1)

Six application kinds. The `container` kind is dropped (decision #31). A general
**logic** block replaces the proposed "background job/schedule" block
(decision #23). Its schedule trigger covers jobs. Payments and email are integration
presets, not kinds.

| Kind | Display name | What it is | Typical L1 content |
|---|---|---|---|
| `frontend` | Frontend | A web app served on a domain. Two modes, see 3.2 | Managed: Go source generated and edited by the platform. Opaque: static artifacts |
| `users` | Users | Sign-up, sign-in, sessions, roles | Email/password auth; magic link and OAuth providers later (out of prototype scope); roles, signup roles, profile fields |
| `data` | Data | SQLite tables per environment with an auto API and access rules (#32) | Tables, columns, relations, indexes, access rules, seed hints |
| `files` | Files | Object storage buckets | Buckets, size and type limits, access rules |
| `logic` | Logic | Backend behavior: endpoints, event handlers, scheduled jobs | A logic graph: triggers, steps, code nodes |
| `integration` | Integration | An external service: outbound API, inbound webhook | Preset (`email`, `http-api`; `webhook-in` and `stripe` later (out of prototype scope)), credential names, event mapping |

The tables of every `data` block live in one SQLite file per environment
(#32), so a table name and a table's stable ID are unique in the project
(names compare as SQLite does, ASCII letter case folded). A change that
writes a taken name is refused, naming the block that has it (issue #126);
a name or ID the change leaves as it was is not checked, so an older model
with a clash still loads, and a restore is not checked. The SQLite plan
then fails only the clashing blocks (each keeps its tables and rows), and
the Data API serves neither table. A column `default` is read by the
column's type when it is written (`internal/sqldefault`): in a text column a
string is the default text, stored as a quoted SQL literal (`unknown`
becomes `'unknown'`); a number column takes a number, a boolean column
`true` or `false`; `NULL` is no value; anything else is refused. A stored
default keeps its value.

The trusted editor listener alone exposes
`GET /api/rows?env=draft|prod&block=<data-block-id>&table=<stable-table-id>`.
It reads the applied environment's table, including private rows, without
mounting the visitor Data API. Responses are not cached. Each page contains
`rows` in key order (up to 100) and, when there is another page, `next`.
Pass that key as `after` on the next request. No writes or filters.

Kind definitions live in one Go registry (section 9). The canvas palette, MCP
tool schemas, validation, snapshot schema, and docs are generated from it.
Nobody maintains a second list by hand.

### 3.2 Frontend modes (decisions #26, #33)

| Mode | Source | Platform may edit code | LLM may edit code | Wiring |
|---|---|---|---|---|
| `managed` | Go, generated from prompts and edited on the canvas (proposed: server-rendered with templ + htmx) | Yes | Yes, at edit time | Generated typed Go clients for each edge |
| `opaque` | Static build artifacts: zip upload, git branch directory, release asset (including v0, React, Lovable exports) | Never | Never | Embedded Caddy serves artifacts; public config (API URLs, public keys) at `/config.json` |

An opaque frontend is a "dumb block": the platform serves prebuilt static
artifacts and injects config. It never reads, rewrites, or upgrades their
code. SSR servers, images, and Dockerfile frontends are out (#31, #33).

Zip upload (issue #64): `POST /api/projects/{p}/artifacts` on the editor
listener (never the served-apps one) takes the raw zip as the body, with
`X-Actor-Type: user` and `X-Actor-Session` headers; other actors get 403.
The server names the file by the SHA-256 of the bytes, stores it read-only
under `artifacts/`, and answers `{"id", "size"}`: 201 when new, 200 when
the same bytes were stored before. A body over `-max-upload-mb` (default
64 MB, also the release download limit) gets 413, and one that does not
open as a zip gets 415. A zip whose central directory holds more than
10,000 entries, or more than 1 KiB of header metadata per allowed entry,
gets 422 `zip_limits`; the entries are counted before `archive/zip` reads
them, here and at deploy, for zip uploads and release zips alike. A
frontend then names it as `{"type":"zip","upload":"<id>"}`. The deploy
verifies the digest and unpacks with its own limits: regular files and
directories only, no absolute or `..` paths, no duplicates, at most 10,000
files and 256 MB expanded. The canvas offers the upload for every source
and sets the source like a typed edit: a source changed meanwhile is never
overwritten without asking. MCP has no upload tool; the canvas inspector's **Upload zip**
button uses this endpoint. Stored zips are never deleted yet.

### 3.1 Logic graph node kinds (L1 inside `logic`)

| Node kind | Role | Ports |
|---|---|---|
| `trigger.http` | Method + path, with `{name}` path parameters. Optional auth through a `users` edge | out |
| `trigger.event` | Fires on an event from a connected block | out |
| `trigger.schedule` | Cron expression + timezone | out |
| `step.condition` | Branch on an expression | in, true, false |
| `step.map` | Shape data with field mappings | in, out |
| `step.call` | Call a connected block: data query, file op, integration, other logic | in, out |
| `step.code` | A readable, ejectable Go function (decisions #18, #24). See section 9.1 | in, out |
| `step.respond` | Return the HTTP response (HTTP-triggered graphs only) | in |

Retries, timeouts, and error handling use per-graph defaults (decision #15).
A `step.call` can only reach blocks that the logic block has an edge to.
This is checked when a change is saved (M6, issue #115), against the final
graph of the change, so a step and its edge can arrive together. A step
whose `target` matches no edge of the right kind (data-api to a data block,
call to a logic block's invoke port, outbound to an integration block) is
refused with the edge to add. A data call must also name a table of that
block that the edge grants, and the edge's mode must allow the action (list
and get read; create, update and delete write). A change that removes or
narrows an edge, or removes a block, that a step still calls through is
refused too. The check and the executor match a call to an edge with one
rule (`internal/calllink`): the port when set, the target by ID or slug when
set, else the only candidate edge. So a call without a `target` goes through
the block's only matching edge and is checked the same way; with several
candidates it is refused until `target` or `port` is set, as the executor
would refuse it. Which fields are empty decides nothing by itself: with an
empty `action`, a call to a logic block runs its only trigger. A call that
the executor can resolve is protected, so removing or narrowing its edge,
or removing its callee, is refused whatever the step sets. The only step
that is accepted while it reaches nothing is an unfinished one: it sets no
`target`, `port`, `action` or `table`, and its logic block has no edge the
executor could resolve it through. As soon as an edge or a field makes it a
call, it is checked. The check covers what a change writes or breaks: a
stored step that could not reach its target before the change, and is left
as it was, is not checked, so older models keep loading and editing. A
restore (`schematic restore`) stands on its own graph and this check does not
apply to it; the executor refuses such a call when it runs. A restore still
gets the expression and HTTP path checks (#77, #110), as before. Renaming a block
that a step calls is not refused, and the step keeps working: every write of
a `step.call` (by the canvas, the LLM, MCP or the HTTP API) also stores the
node ID of the block that `target` names in `targetId`, and for a call to a
logic block the ID of the trigger that `action` names in `actionId`. The
platform manages both fields; a writer sets `target` and `action` only. The
ID is resolved when the step is written: through the logic block's matching
edge, else as a block ID, else as a top-level slug in the graph as the change
has it at that operation (so the step may come before its edge in one
change). The check, the compiler and the executor prefer the ID while it
names a block (a trigger of it) of the graph; an ID that names nothing is
ignored and the name decides, as for a step stored before these fields. A
rename does not rewrite the steps that call the block: their stored `target`
and `action` are labels that the next write of the step refreshes. A write
that changes `target` (or `action`) resolves it again and replaces the ID,
also when the old ID is sent along; a write of only the ID points the step
at that block and refreshes the label, and is refused when the ID names no
block (no trigger of the callee, for `actionId`); a write that changes
neither keeps both. Each name and ID pair is one reference for M3: a write
that changes the block (trigger) it reaches counts as a write of both
fields (`model.ImpliedWriter`), so an LLM write of only `targetId` under a
person's pinned `target` is a proposal. Those implied fields are the
operation's conflict touches too, so a stale proposal accepted after a
newer choice on the other field is a conflict. A reset of either field
resets its fixed partner too (`model.PathPairer`: target with targetId,
action with actionId), value and provenance, whether or not the reference
changes, so the LLM may change the reference again. It never touches the
other pair: after a target reset a person's action choice stays theirs,
and a reset that leaves that action naming no trigger of the restored
block is refused. A refresh of the name for the same
block is no new choice: it is not checked against pins and leaves the
field's provenance as it was. The edit-time check compares what a written
step reaches by node ID, so a step pointed at another block under the same
name is checked as a new call. The compiled step, `read_model` and the LLM prompt context show the
current slug (`kinds.CurrentCallTargets`). A text snapshot holds the stored
config, because restore must reproduce the generation's semantic hash; its
`targetId` stays valid because restore keeps node IDs. A step stored before
`targetId` keeps resolving by slug, breaks on a rename as before, and gets
its ID on its next write.
The same check covers the `action` (issue #126): a data call takes list,
get, create, update or delete; an integration call takes the one action of
its preset (`send` for email, `request` for http-api; the table is in
`internal/calllink`, which `runtime/integration` runs by); a call to a logic
block names one of its triggers by ID or slug, or none when the callee has
exactly one. A data or integration call without an action is still being
written and is not checked. A change under a step that makes its action
wrong (another preset, a removed trigger, a second trigger under an empty
action) is refused naming the step; renaming the trigger a step names is not,
and the step keeps running it through `actionId`.
Go code steps name their targets in their source, so only the runtime
checks them (section 9.1).

Executor contract (M4.2, `runtime/logic`):

- A run starts at one trigger and follows flow edges; each step receives the
  output of the step before it. Expressions see `input`, `trigger` (the
  payload that started the run) and `steps` (outputs by slug). In
  `step.call` input and `step.respond` body and headers, a string starting
  with `=` is an expression (`==` escapes a literal `=`).
- HTTP triggers keep `trigger.body` unchanged. For
  `application/x-www-form-urlencoded`, `trigger.form` also maps field names
  to decoded strings from the body only. It is empty for malformed escapes,
  invalid UTF-8, empty or repeated names, more than 128 fields or more than
  64 KiB. Check required fields before using them.
- Expressions are checked when a step is saved (issue #77): one that does not
  compile is a validation problem on its field, for example
  `/fields/total: invalid expression at 1:6`. The problem gives the field
  path and a position, never the expression text. The check and the executor
  compile with one shared configuration (`internal/logicexpr`: variables,
  builtin allowlist, size limits), so they accept the same expressions. The
  check covers what an edit writes: an expression a step already had is not
  checked again, so a model stored before the check still loads, compiles,
  and stays editable; such an expression still fails when its step runs.
- `step.call` to a data block takes `action` (list, count, get, create, update,
  delete), `table`, and `input` (`id`, `values`, `limit`, `after`, `where`).
  It goes through the Data API in-process with the logic block as the
  consumer, so the edge's tables and mode apply. Count needs read access and
  takes the same optional `where` as list (an object of column equalities or
  a list of `column:op:value` filters). It returns `{"count":N}` for all
  matching visible rows, ignoring `limit` and `after`. The Data API equivalent
  is `GET /tables/{table}?count=true` with optional repeated `where`.
  List and count return HTTP 400 for malformed query strings instead of
  silently dropping malformed filters. If supplied, `count` must appear
  once and be `true` or `false`.
- A table whose read or write rule is `logic-only` is reachable in that
  direction only by a logic block, through a data-api edge that grants the
  table and the mode (issue #75). This covers `step.call` and the data host
  function of code nodes, which uses the same path. The Data API knows a
  logic call by a request context value (`runtime/internal/caller`) that only
  the executor sets; Go's `internal` rule keeps every package outside
  `runtime/` from setting it, and no HTTP header maps to it. On the Data API,
  from a frontend or any other HTTP client, `logic-only` is 403 whatever headers are
  sent. A logic block without such an edge stays denied. To a logic block it takes
  `action` (a trigger of the target) and runs that graph. Other ports answer
  "not supported yet". `step.code` builds and runs a Go code node (section
  9.1); its input is the previous step's output, its result the step's output,
  and a code step without an engine fails with "no code engine".
- Timeout (`timeoutSeconds`) bounds a whole run. `retries` re-runs a step
  that failed with a transient error (a Data API 5xx).
- A `trigger.http` path matches exactly. A `{name}` segment (Go ServeMux
  pattern syntax) matches any one non-empty segment, and its value reaches
  the graph as `trigger.params.name` (issue #78): `GET /orders/{id}` answers
  `/orders/42` with `trigger.params.id == "42"`. `trigger.params` is an
  object on every HTTP run, empty without parameters. A value cannot hold a
  `/`. `{name...}` and `{$}` are refused, as are `*`, `[`, `]` and `%`.
  Literal segments match without regard to case, like every Caddy path
  match. Two triggers of one logic block with the same method that can match
  one path are a validation problem, including a literal segment that a
  `{name}` also matches (`/orders/new` beside `/orders/{id}`). The check
  covers triggers whose method or path an edit writes, so models stored
  earlier still load. Paths are parsed by `internal/routepath`; nothing
  registers them on a live `http.ServeMux`, which panics on bad patterns.
  Caddy matches a parameter with the glob `?**`. Paths without braces route
  exactly as before.
- `trigger.event` fires on `<table>.created|updated|deleted` (`*` for any
  table) from the data block named in `source`.
- Each run leaves a record (timings, status, error text and, for a failed
  code step, an error class; never payloads or secret values) in a bounded
  in-memory ring per environment (100 per block, lost on restart), listed by
  `GET /api/projects/{p}/environments/{env}/blocks/{b}/runs` for `env` draft
  or prod; `GET /api/projects/{p}/blocks/{b}/runs` stays as the draft alias.
  Before the first promote prod answers an empty list. A record is kept when the run ends,
  so there is no running state, and lists are ordered by when runs finished,
  the last first (runs can overlap). Error text is cut to 300 bytes on a
  character boundary and ends with "…" when cut.
  `GET /api/projects/{p}/environments/{env}/runs/latest` (draft alias
  `GET /api/projects/{p}/runs/latest`) gives the latest outcome of every logic
  block in one answer: the run that finished last, kept apart from the ring
  so it outlives it (a skipped schedule fire ran nothing and does not count).
  When a new model is published to an environment, the records and outcome
  of blocks it no longer has are dropped there. When runs end, the event
  stream sends a `runs` event, `{"blocks":[...],"env":"draft"}` or
  `"env":"prod"`, coalesced per environment: one broadcast at a time, the
  next at least a second after the previous one returned. A client that
  reads no `env` treats the event as draft. The inspector lists a logic
  block's runs, with a Draft / Prod switch once prod exists, and the canvas
  marks a block whose last run failed (error, timeout or rejected event)
  until a later run succeeds: "Last prod run failed" when the latest prod run
  failed, which wins over a draft failure, otherwise "Last run failed".

## 4. Ports, edges, and the access graph

Each kind declares ports. A port provides or consumes one **capability**:

| Capability | Provided by | Consumed by |
|---|---|---|
| `http` | frontend, logic (HTTP triggers) | (public routes) |
| `identity` | users | frontend, data, files, logic |
| `data-api` | data | frontend, logic |
| `objects` | files | frontend, logic |
| `invoke` | logic | frontend, logic |
| `outbound` | integration | logic |
| `events` | users, data, files, integration | logic (via `trigger.event`) |

An edge always runs from a consumer port to a provider port with the same
capability. Validation rejects any other pair.

L1 flow edges also run consumer-to-provider: a step's `in` connects to the
previous node's `out` (or branch port). Renderers draw flow arrows reversed
from the stored edge direction, so the drawing follows execution order.
L1 edges connect children of the same parent block only.

At block level, `logic` consumes `events`. A configured `trigger.event.source`
must name the ID of a block connected to its parent logic's `events` port.

**Rule: edges are permissions.** A block can reach only what it is connected
to. The binary enforces the access graph in-process through the Data API
and per-edge host functions (#32). It checks table and mode scope on every
call; there are no per-edge database roles or network attachments. With no
edge, there is no authorized Data API path or host function. For non-experts,
the drawing then doubles as the
security model, and agents cannot add access without a visible edge.

Edge config (optional) narrows the grant: for example `data-api` edges carry
`tables: [orders]` and `mode: read`. An omitted edge config grants all tables
of the data block with mode `read` (lead default). Explicit choices are
recorded with provenance like any other field.
The registry exports edge schemas alongside kind schemas. For `data-api`,
`tables` is an optional array of table names that exist in the target data
block, and `mode` is optionally `read`, `write`, or `readwrite`. Other
capabilities accept an empty object until their config fields are defined.

The canvas edits edge config through the edge inspector (issue #112): a
checkbox list of the provider's tables ("All tables" is the omitted field)
and an access select, saved as one `edge.configure` merge patch from the
user actor. When the Link tool creates a `data-api` edge, its connect step
shows the grant and preselects read and write on all tables, so a new
frontend can write; it sends that choice as an explicit
`{"mode":"readwrite"}`. The meaning of an omitted config does not change:
stored edges, and edges that an agent or the LLM creates without a mode,
still read only.

## 5. Provenance and pinned choices

Every config field value records its **source**: `default` (registry),
`llm`, `user`, or `agent` (MCP or API). It also records the operation that
set it, and for `llm` a short rationale.

Rules:

1. The LLM runs only while a user edits (decision #20). It produces normal
   operations. The reconciler and compiler never call it.
2. An `llm` operation cannot overwrite a field whose source is `user` or
   `agent`. It can propose the change. A person accepts the proposal, and the
   accepted change is recorded as `user`.
3. "Reset to default" removes the user value and restores the `llm` or
   `default` value it replaced.

This is how "LLM applies sane defaults, every choice can be overridden"
(decision #1) becomes enforceable instead of a UI convention.

Sources are recorded on the leaves a write sets. The inspector shows a field
the source of the row at its path or its nearest ancestor. A field with no
such row but rows below it (a JSON-kind field such as a frontend's `source`)
shows the source those rows share, or `mixed` when they differ; that chip
offers no reset, because reset acts on a row at the field's own path.

**Lists whose items carry ids (M3).** An array whose every item is an object
with a non-empty string `id`, unique in the array, is id-keyed: data
`tables`, their `columns` and `indexes`, and a users block's `roles` and
`profileFields` (the kinds guarantee those ids). The rule is structural, so
it holds for any such array in a config. Provenance paths go into such an
array by item id with the segment `~[` + id + `]`, the id escaped as a JSON
pointer token (`~0`, `~1`):
`/tables/~[t-orders]/columns/~[c-orders-total]/name`. A JSON pointer escapes
`~` in a key as `~0`, so no key or index segment starts with `~[`, and the
two cannot collide. Package `internal/fieldpath` reads these paths for the
model, the LLM edit loop, the snapshot and the inspector.

A merge patch still replaces an id-keyed array whole, but its leaves are
found by comparing the stored array with the new one, normalized, item by
item:

- a changed field of an item both hold is one leaf;
- an added item is all of its leaves, defaults the registry fills in
  included, so the writer owns each field and a later edit of one field by
  someone else is recorded for that field alone;
- a removed item is one deleting leaf at the item's path, so a person's
  deletion pins the absence of that id (an item with a new id is another
  item);
- order is not provenance: an order-only change sets no leaf, is never a
  proposal and moves no pin. Reset of a removed item appends it.

So a person's pinned choice wins per field: after a person renames one
column, the LLM can add another column or table directly; an LLM write that
changes the renamed name, or removes or re-adds that person's item, is a
proposal. The check is per operation: an operation that touches any pinned
leaf becomes a proposal whole, and one that touches none applies. (Splitting
an operation into an applied and a proposed part is not done: accept
re-applies the proposal at its own base revision, so an applied part would
make it conflict.) An array without ids stays one leaf, as before.

A row at the path of an id-keyed array itself (an empty array written whole,
or a row from before schema version 5) holds no pin of its own. The first
write into the array spreads it over the leaves of the items it covered; the
version 5 migration does the same for every stored row, one transaction per
project, idempotently. A `user` or `agent` row that replaced an id-keyed
list (or nothing) pins exactly the leaves its choice changed from the value
it replaced (each keeps its own replaced value) and the items it removed; a
removed item keeps its fields' rows for reset, as a deleted object does. The
other leaves go back to the replaced value's source. A `user` or `agent` row
that replaced anything else (null, a scalar, a list without ids) pins every
leaf and stays at the list's path as its anchor (`Replaced.Anchor`): the
only row that can reset the whole list to that value. An anchor pins writes
of the list as a whole (replacing or deleting it), not writes into its
items. A row that swallowed rows below it (its `Subtree`) also stays as the
anchor; when it replaced an id-keyed list, its leaves are still compared
with that list, each keeping its own replaced value and, for unchanged
leaves, the source of its swallowed row. An `llm` or `default` row gives every leaf its source. A present
`null` is a value: writing a list over it replaces it whole, so a reset can
bring the `null` back. An `llm` or `default` row at the path of an item that
exists (a removed item a reset brought back) is spread over the item's
fields before one of them is written.

A proposal is shown as the store would write it: the API normalizes each
config the proposal merges with the kind registry (`edit.ProposalViewNormalized`)
before it compares, against the graph as it is just before each operation
(as the store validates a write), so defaults the LLM left out are not
listed as removed, and what normalization changes is listed: a column ref
that follows a renamed table, and the other field of a step.call name and
ID pair (the validator's implied writes).
A whole item the proposal adds or removes reads as a sentence ("store:
orders  add column status (text)"), never as JSON or ids.

Conflict detection (section 6) is unchanged: touch keys come from the patch,
so two writes to one list still conflict even when they change different
items.

## 6. Operations, revisions, generations

### 6.1 Operations

All writes are typed operations (decision #2). The canvas UI, MCP, HTTP API,
and the LLM call the same operation layer. Operations travel in a **change**
(a batch that applies atomically and produces one revision).

v1 operation set:

| Operation | Effect |
|---|---|
| `node.add(kind, parent?, slug, config?)` | Add a block (no parent) or L1 node (parent) |
| `node.remove(id)` | Remove a node and its children and edges |
| `node.rename(id, slug, displayName)` | Rename. Never recreates infrastructure |
| `node.configure(id, patch)` | JSON merge patch on config, validated against the kind schema |
| `node.setIntent(id, text)` | Set intent text on any node (#36) |
| `note.add(nodeId, body)` / `note.resolve(id)` | Append to a node's notes thread with actor/session attribution, or mark a note resolved |
| `ink.add(...)` / `ink.remove(id)` | Add or remove non-semantic pen strokes (#35) |
| `edge.connect(from, fromPort, to, toPort, config?)` | Add an edge |
| `edge.configure(id, patch)` / `edge.disconnect(id)` | Change or remove an edge |
| `override.set(nodeId, resourceKey, path, value)` / `override.clear(...)` | L2 override |
| `layout.set(nodeId, x, y, w, h, collapsed)` | Position only |
| `env.setValue(env, key, value)` / `env.setSecret(env, name, value)` | Environment values and secrets |
| `env.promote()` / `env.rollback(generation)` / `env.refreshDraftData()` | Environment actions |

Each change carries `baseRevision` and an idempotency key. The server rejects a
change when a field it touches changed after `baseRevision`. Non-overlapping
concurrent changes both apply. Railway's stale-plan guard (`configEtag`) is
the precedent; this applies the same idea per field.

### 6.2 Layout is not semantics

Positions, sizes, and collapse state live in a separate table. They are
excluded from the semantic hash. Moving a box creates no revision of the
semantic model, no plan, and no generation.

Every top-level node has a stored layout (issue #103). When a change adds a
top-level node and does not set its layout, the store places it in the same
transaction, after the change's operations: default size, first cell of the
automatic grid (`model/grid`, row by row) that comes within the grid margin
of no stored layout, in node ID order. This holds for every writer: canvas,
HTTP API, MCP, the in-app LLM, and restore.

The grid is narrow first (issue #125): two columns, origin (40, 40), pitch
272 by 160 dp. Two default blocks and the 96 dp gap between them are 448 dp
wide, 336 px at the readable zoom 0.75, so the camera fit shows both columns
whole on a 360 px phone with 12 px at each side, and a phone pans only
vertically for more rows. The gap holds an edge label such as `data-api`
(65 dp at 0.75). A desktop shows the same stored layout as a two-column
stack. There is no per-device layout, and a change of the grid never moves
a block that already has a stored layout. On the canvas, **Add** places the
new block in a free spot near the middle of the view and inside the width
the view shows.

Placement writes no operation of its own and is presentation like
`layout.set`. Because the position is stored before any reader sees the
node, every tab draws the same place, and moving, adding, or removing one
block never moves another. Schema version 4 places the nodes that older
stores left without a layout, once.

Pen strokes live in `ink` and follow the same rule. Presentation updates
still need live delivery. The server keeps one monotonic event sequence for
every broadcast event: semantic changes, layout, ink, notes, and plan status
(lead default). SSE `id:` and `Last-Event-ID` carry that event sequence.
Reconnect resumes after the last event sequence, including layout-only and
ink-only changes. Revisions remain the conflict-check basis for writes.

Every node has `intent` text. Its notes form a visible thread. Operations
record actor and session; the UI timeline can show the founder, external
Claude or Codex sessions, and the in-app LLM (#36). Tasks stay in GitHub.
Notes are not executable configuration; whether notes affect the semantic
hash is open. Intent is model content and reaches edit-time prompts.

### 6.3 Revisions and generations

- **Revision:** a counter that increases with every accepted semantic change.
  The draft head is the latest revision.
- **Generation:** an immutable record of a model state that was applied to an
  environment (decision #5). It stores the canonical model, its semantic
  hash, the stack version, the plan, and the result.
- **Draft** applies the head revision after a short debounce, so a burst of
  edits becomes one draft generation. Draft generations get a separate
  sequence from prod generations.
- **Incomplete blocks** (issue #113). A block that is still being edited, a
  table without a column, a frontend without a source or a schedule trigger
  without a cron expression (issue #117), is incomplete, not failed. The compiler lists it (`ResourceGraph.Incomplete`) with what is
  missing, together with every resource that depends on it (a frontend's
  route waits for its site; another block's resource reads "Waits for block
  ..."). The draft applies and publishes everything else and reports the
  block and the draft as `incomplete` (the top bar reads `Draft · partial`,
  the block `Incomplete: ...`). Such a pass records no draft generation,
  like a failed one; the pass that completes the model does. Promote refuses
  a draft with an incomplete block and names each one.
- **Authorization is never broader than the current model** (review of
  #113). A grant never waits: an access policy is compiled from the current
  edge and grants only the complete tables (an incomplete table is not
  reachable yet), and auth bindings and logic links depend on nothing that
  can be incomplete. The draft keeps what an incomplete resource deployed
  before only inside its adapter (a table and its rows, a site's files, a
  schedule: the adapter gets the last applied version and plans no change).
  Publish gets the current complete graph only, so a kept resource is not
  served and no earlier route, permission or logic version runs (a kept
  schedule job still fires, but the logic runtime no longer knows its
  trigger and runs nothing). A
  data-bearing resource that exists and turns incomplete (every column of a
  table removed) fails its block: the table and its rows stay, and the Data
  API does not serve it until it has a column again. After a server restart
  the draft no longer knows the last applied version; the adapter's
  destructive drop of such a table is then left out instead, with the same
  result.
- **Promote** creates a prod generation from the current draft generation.
  The plan is shown first, and a database snapshot runs before apply
  (decision #21).
- **Rollback** creates a new prod generation whose model equals an earlier
  one. Data-bearing changes in it go through the destructive gate
  (decision #21).

### 6.4 Stack version pinning

The compiler output depends on the model **and** on the curated stack (libraries,
versions, compiler rules). A binary upgrade could therefore change a running
system with no model change, which breaks the intent of decision #20.

Rule: every generation records `stackVersion`. A new binary keeps compiling
existing environments with their pinned stack version. A newer stack shows as
"stack upgrade available", with its own plan, and applies only on promote.
This is the NixOS `flake.lock` idea.

## 7. Stable identity

- Every node and edge gets a ULID at creation. IDs never change.
- `slug` is human-readable, unique within its parent, and used in the
  snapshot and in UI paths. Renaming changes the slug, not the ID.
- Elements inside config arrays that map to data get their own stable ID
  too: columns, indexes, buckets, roles. Renaming a column changes its name
  and keeps its ID, so the planner emits `RENAME COLUMN` where SQLite
  supports it, or a data-preserving table rebuild otherwise. A rename never
  uses drop plus add. Without stable IDs, a rename looks like data loss.
- Resource keys (L2) are `<nodeId>/<resourceName>`. In-process adapter
  ownership metadata carries project ID, environment, node ID, and resource
  key. The reconciler prunes only resources it owns. Exact metadata storage
  is open; `observed_resource` remains a rebuildable cache.

## 8. Environments

| Item | Draft | Prod |
|---|---|---|
| Model | Head revision | Promoted generation |
| Data | SQLite file copy of prod (#13, #32), refreshed by `env.refreshDraftData()`. Empty before the first promote | Real, one SQLite file per environment |
| Egress | No direct internet. All outbound traffic goes through the platform egress proxy. Email is captured, payment presets use test mode, webhooks are recorded (decision #17) | Normal |
| Integration credentials | Draft-scoped values (test keys). A missing test key stubs the integration | Live keys |
| Domain | `draft.<domain>` (proposed) | User domain |

Environment values and secrets are scoped per environment. Secret values are
encrypted in SQLite and never appear in snapshots, generations, or LLM
prompts. The model refers to secrets by name only.

As built in M4.6: values and secrets are set through the environment
endpoints and the Environment panel, not as operations, so no op payload,
timeline entry or snapshot holds a value. A secret is sealed with AES-256-GCM
under a per-install key file (`secret.key` in the data directory, mode 0600,
created on first start); each ciphertext is bound to its project, environment
and name. The API lists a secret by name with at most a four character hint
and never returns it. Key rotation is out of scope: replacing the key file
leaves stored secrets unreadable until they are set again. The `email` preset
holds a from address, an optional reply-to and an `apiKey` credential name;
the `http-api` preset holds a base URL, an auth style (none, bearer, header,
basic), default headers and credential names. A call on an integration edge
resolves the names at call time; a missing credential stubs the call (the
request is recorded and never sent, mail is captured with `stubbed: true`).

As built in M5.1 (no decision changes): prod is a second environment in the
same process. It has its own SQLite file, users databases, Data API, logic
executor and scheduler, and shares the adapters, the code engine, the egress
and the embedded Caddy with the draft; its routes sit under `/prod/` on the
apps address until domains exist. A promote is manual and has three parts. Plan
(`POST .../promote/plan`) compiles the draft head for prod, asks every adapter
for its plan against what prod runs, and words it per block with the safety
class and the reason of each step; resources that no adapter owns (routes,
permissions, users, logic) are listed as safe additions or disruptive removals.
Confirm (`POST .../promote/confirm`, user actor only) approves one plan ID,
re-plans, rejects a stale ID with the new plan, needs `confirmDestructive` for
a plan with a destructive step, and applies in the draft's order (static, SQLite,
schedules, then auth, Caddy, Data API, logic). A table drop or destructive
rebuild binds approval to the row count shown in the plan. Edits and a delete
followed by an insert that leave the count unchanged do not invalidate approval.
Neither do writes to tables with no destructive step in the approved plan.
If a writer keeps changing the count, stop or remove it before deleting the table.

SQLite checks the counts after the snapshot, before any adapter applies, and
again under the write lock in its apply transaction. A mismatch at either
check leaves the rows intact and fails the generation. If nothing applied,
the user gets a stale response and a new plan. If an earlier adapter already
applied, the user sees a failure listing what changed: a site may already be
live or removed while the database and API stay unchanged.

Each promote records a prod
generation (canonical model JSON, semantic hash, stack version, plan text and
a result in words). The prod pointer moves only when every step applied and
the publish succeeded; a failed generation says what applied, prod keeps
serving the previous generation's routes, and an adapter step that already
applied is not rolled back (a SQLite plan is one transaction, a site switch
one rename). After a start prod re-applies its current generation from the
stored model without recording a new one.

Prod egress goes through the same single outbound path with no allowlist and
no exception: requests dial public addresses only, email goes to the
configured mail transport (`--prod-smtp`; without one prod email fails and is
not captured), nothing is written to the capture inbox, and only metadata is
kept in memory (time, source, destination host, status). A prod integration
reads credentials from the prod environment only; a name that is not set there
is an error, never a stub and never the draft value.

Refreshing draft data happens on request, not on every edit. Copy time grows
with database size (open risk in platform-description.md).
Draft refresh and pre-promote snapshots use consistent SQLite file copies
(#32). The copy procedure must account for active writes and WAL state.

As built in M5.4 (no decision changes): the refresh is a user action in the
Environment panel ("Refresh draft data from prod"). `GET .../environments/
draft/refresh` words it ("Replaces draft data with a copy of prod generation
N; draft changes to data are lost", plus what is kept); `POST` with the user
actor, `confirm: true` and that generation runs it. Before the first promote it
is refused with "Promote first; draft data starts empty". A promotion running,
or prod moving to another generation before the swap, refuses it too (409, with
the new wording for a stale generation). The copy is the snapshot code's
`VACUUM INTO` into a hidden file inside the app data directory, synced; any
leftover draft journal is recovered and the directory synced, then the file is
renamed over `draft.sqlite` through an `os.Root` and the directory synced again
(a failure of that last sync still re-plans on the copy and is reported). A
prod or draft path that is a symlink is refused; prod is only read. It runs inside the draft
loop's pass lock and with the draft Data API paused: requests in flight finish
first, new ones (HTTP routes, logic steps and code nodes, which all reach the
data through the Data API) wait up to 30 s and then get 503, the cached handle
is closed before the rename, and the draft plan runs on top of the copy before
requests resume. A table or column only the draft has is applied again; a step
that removes data waits for the usual confirmation. Only the app database is
copied: users databases, environment values and secrets stay per environment,
so draft users are kept and rows that prod users own belong to no draft user.

## 9. Go structure: one registry, one compiler contract

The interface below is the target contract. `Compile` joins `Kind` in M2.1,
when resource, stack, and environment contracts exist. In M1.5, `Migrate`
copies configs at the current version only; it rejects other versions until
a later schema version introduces a migration.

`ModelView` supplies read-only node lookup (including kind, parent, and
config) by ID and an edge list from the same change transaction. Validation
returns normalized config with defaults filled only where absent; the model
stores those additions with source `default`, preserving explicit values and
their provenance. Schema problems carry JSON pointer paths and messages in
deterministic order.

```go
// Kind is the single definition of a node kind. The palette, MCP schemas,
// validation, snapshot schema, and docs are generated from Registry.
type Kind interface {
	ID() string                       // "data", "step.code", ...
	Version() int                     // config schema version
	Layer() Layer                     // System or Content
	AllowedParents() []string         // "" for top-level blocks
	Ports() []Port                    // capability + direction
	Schema() *jsonschema.Schema       // config schema, with defaults
	Migrate(from int, cfg json.RawMessage) (json.RawMessage, error)
	Validate(n Node, m ModelView) []Problem
	Compile(n Node, m ModelView, s Stack, env EnvView) ([]Resource, error)
}

// Compile is pure: no I/O, no clock, no LLM. Same inputs give byte-identical
// output, which golden tests pin.
func Compile(m Snapshot, s Stack, env EnvView) (ResourceGraph, []Problem)
```

### 9.1 Go code nodes (decision #24)

Everything the platform runs or generates is Go, including code nodes.

- **Build.** Each code node is a small Go program compiled with
  `GOOS=wasip1 GOARCH=wasm`.
- **Run.** The platform executes the module in wazero, a pure-Go WASM runtime,
  so the binary needs no CGO and no container per node.
- **Sandbox.** The guest gets no file system, no network, and no environment.
  It sees only host functions that the platform injects, one set per edge of
  the logic block. A code node therefore cannot reach any block it has no edge
  to (M6), and in draft its outbound calls go through the in-process egress
  path, `runtime/egress` (M9).
- **Contract.** A code node is one file, `package main`, with
  `func Run(ctx schematic.Ctx, in T) (U, error)`. The platform adds a generated
  `main` that calls `schematic.Serve(Run)`: it reads the step input as JSON into
  T, calls Run, and writes `{"ok":true,"result":...}` or `{"ok":false,"error":...}`
  to standard output. The SDK (`sdk/schematic`, import path
  `github.com/lawzava/schematic/sdk/schematic`) exposes only the host functions:
  `ctx.Data(action, table, input)` and `ctx.Call(target, action, input)`, both
  taking the shapes of `step.call`, and, over an `outbound` edge to an
  integration block, `ctx.Send(target, input)` (email) and
  `ctx.Request(target, input)` (HTTP). The last two reach `runtime/egress`, the
  only way out: in draft email lands in the capture inbox and is never
  delivered, a request is recorded and not sent unless its host is on the draft
  allowlist (M4.5, M9). `step.call` with `action: send` or `request` on an
  integration block does the same. Eject emits the same function with an SDK
  implementation over ordinary Go clients, so the code stays readable.
- **Build (M4.4).** `runtime/code` writes the source as `node.go` next to the
  generated main and the embedded SDK source in a per-node module under the data
  directory, and runs `go build -trimpath` with `GOOS=wasip1 GOARCH=wasm`. The
  environment is built from nothing: `GOPROXY=off`, `GOTOOLCHAIN=local`, no
  CGO, its own `GOCACHE` and `HOME`, so a node can import the standard library
  and the SDK and nothing else. Builds have a timeout (default 2 minutes) and
  run at most half the CPUs at a time; concurrent builds of one source share
  one build. The module is cached on disk by SHA-256 of the source, the SDK
  source, the SDK version, the generator version and the Go version. Build
  errors are reduced to `node.go:LINE:COL: message` lines (at most 10); host
  paths are removed and a bad `Run` signature (or a `func main`) is reported
  as such. They reach the run record (error class `build`) and the block's
  code status (`Executor.CodeStatus`), which a model swap refreshes in the
  background. The build is part of the draft pass (issue #126): after the
  publish, a logic block whose code step builds reads `pending` ("Building
  step x."), and the pass waits for the build without holding the loop
  (`loop.Config.Builds`, woken by `Loop.BuildsChanged`). A step that does not
  build fails its block with "Step x does not build: node.go:LINE:COL: ...",
  the pass shows failed and records no draft generation, and the other blocks
  apply. The block's triggers stay served and answer with the build error; the
  previous build of the step never runs in its place. Promote builds every
  code step of the head first and refuses the plan, naming the block, when
  one does not build. A failure of the server rather than the source (class
  unavailable or timeout: a full build queue, a toolchain whose probe did not
  answer within `ProbeTimeout`, a go command that no longer starts, which
  also drops the probe, a build file it could not write) is
  `code.Temporary`: the block stays pending ("The build service is busy;
  retrying.") and the build is retried with backoff (1 s doubling to 15 s).
  The 3-minute budget is one deadline for the whole preparation, attempts
  included; a newer model or shutdown ends it at once. Then the block fails with a message that says the
  code may be fine; promote reports it as a temporary problem ("The code could
  not be built right now. Try again."). Such messages never carry host paths:
  the engine logs the original error and reports a fixed sentence.
- **Run (M4.4).** Every run is a fresh instance of the compiled module: a Go
  wasip1 module is a command that cannot be re-entered, so there is no state to
  leak between runs and no reactor reuse (decision: not used; revisit only with
  a measured need). Limits: 64 MiB of linear memory, 1 MiB input, 1 MiB
  output, 100 host calls of at most 1 MiB each, and the run's deadline
  (wazero closes the module when the context ends, so `for {}` stops). The guest
  has no file system, no arguments, no environment and no sockets; it sees the
  real wall and monotonic clock (deliberate: the Go runtime needs one and
  nodes call `time.Now`) and random bytes. Error classes in run records: build,
  unavailable, timeout, memory, output, input, panic, code (Run returned an
  error), host (the node uses a host function its block has no edge for).
- **Host functions (M6).** The host module `schematic` is created per set of edges:
  `call_data` exists only when the logic block has an edge to a data block,
  `call_logic` only when it has an edge to a logic block, and no module exists
  at all without edges. A node that imports a missing function does not start
  (class host). Data calls reuse the `step.call` path: the Data API in-process
  with the logic block as consumer, so the edge's tables and mode apply a
  second time. Calls to other logic blocks go through the executor.

Probe on the dev VPS (Go 1.27.3, wazero latest, 4.4 MB module that sums JSON
orders from stdin):

| Step | Time |
|---|---|
| Go build, first ever (cold stdlib cache) | 13.0 s |
| Go build after an edit (warm cache) | 0.23 s |
| wazero compiler mode: load / run | 3.1 s / 5 to 8 ms |
| wazero interpreter mode: load / run | 0.22 s / about 30 ms |

Rule: draft runs a freshly edited node in interpreter mode (about 0.5 s from
edit to first run) and swaps to compiler mode once a background compile,
kept in wazero's compilation cache (on disk, so a restart does not repeat it),
finishes. Prod always runs compiler mode and waits for it. This is one runtime
with two modes, not two runtimes. The platform warms the wasip1 build cache at
install (the Dockerfile runs `tools/codewarm`, which builds with the server's own
build code) so users never see the cold build.

Measured in M4.4 on the dev VPS (Go 1.27.3, wazero 1.12.0, the same 4.4 MB
sum module, 32 MiB limit; `go test -run TestM44Timings -v ./runtime/code`):

| Step | Time |
|---|---|
| Warm build after an edit | 0.19 s |
| Interpreter load | 0.17 s |
| First run, interpreter | 33 ms |
| Edit to first run, warm | 0.40 s (target: under 1 s) |
| Compiled code ready after the edit | about 1.9 s |
| Run, compiled | 11 ms (includes a fresh instance) |
| Cold build of the 35-package warm-up node | 3.9 s |

### 9.2 Canvas UI (decisions #27, #34, #35)

The canvas UI is Go compiled to WASM (`GOOS=js GOARCH=wasm`) and runs in the
browser. It calls the same operation API as MCP and never holds truth: the
server validates every change.

Gio draws the canvas. A thin `syscall/js` bridge creates DOM inspector,
forms, and text inputs. A Pointer Events bridge handles pen detection,
pressure, and palm rejection; Gio alone reports pen as touch.

Blocks and capability-labelled arrows use rough strokes and a hand font by
default, with a clean toggle. Pen ink is a non-semantic annotation layer
from MVP 1, stored in `ink` and excluded from the semantic hash like layout.
The LLM reads ink later. The inspector is a right sheet on desktop/tablet
and a bottom sheet on phone. The toolbar is left vertical on desktop/tablet
and bottom on phone. See ui-rubric.md for screenshot criteria.

Size check from the 9.1 probe: a trivial Go program is 4.4 MB as wasip1 WASM.
A UI build will be larger. Mitigations: Brotli or gzip on the wire, long-lived
caching by content hash, and a TinyGo build later if load time matters.
Measure load time on a mid-range Android tablet before committing.

Spike results (2026-10-30, `spike-gio-canvas/`, Gio v0.10.3, Go 1.27.3):

| Measure | Result |
|---|---|
| main.wasm raw / gzip -9 / Brotli q11 | 10.07 MB / 2.70 MB / 1.95 MB |
| Strip (`-s -w`) saving | about 230 KB (2%) |
| Build: cold cache / warm | 11.8 s / 0.4 to 1.1 s |
| First frame, headless Chromium on the VPS itself (no real network) | 224 ms (Go main started at 165 ms) |
| Drag block, edges follow, wheel zoom about cursor | Work (checked by mouse automation and screenshot) |
| Pen pressure, tilt, pen source | **Not available.** Gio's `pointer.Source` has only `Mouse` and `Touch`; its browser backend (`app/os_js.go`) uses mouse and touch events, never Pointer Events |
| Pinch zoom | Not built in; needs two-pointer tracking |

Findings:

- Browsers only advertise Brotli over HTTPS. Over plain HTTP the spike
  served gzip (2.70 MB). Production must use HTTPS to get 1.95 MB.
- The sketch layer needs pressure. Options: a small Pointer Events listener
  through `syscall/js` that feeds pressure into the Go app, or a Gio patch
  upstreamed. Both keep the app in Go.

Tablet check (2026-11-01, the founder's Android tablet over the private
network, plain HTTP):

| Measure | Result |
|---|---|
| First frame, first load | 1,004 ms |
| main.wasm transfer (server log) | 2.70 MB gzip in 420 ms; the reload got `304 Not Modified` |
| Drag with finger and with pen | Smooth |
| Pen reported as | `Touch` |

Verdict: a Go WASM canvas is viable for v1 (decision #27 holds). Because
the pen arrives as `Touch`, the app cannot tell pen from finger. The sketch
layer therefore needs the Pointer Events listener for pressure, pen
detection, and palm rejection.

The reconciler consumes `ResourceGraph` only. In-process resource adapters
for SQLite, static frontends, embedded Caddy, and schedules implement
observe, diff, apply, and a safety classifier. They do not read the canvas
model. There is no Docker or Postgres adapter (#31, #32).

## 10. SQLite schema (v1)

```sql
CREATE TABLE project (
  id TEXT PRIMARY KEY, name TEXT NOT NULL,
  head_revision INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);

-- L0 blocks and L1 content share one table; the registry defines kinds.
CREATE TABLE node (
  id TEXT PRIMARY KEY,                 -- ULID
  project_id TEXT NOT NULL REFERENCES project(id),
  parent_id TEXT REFERENCES node(id),  -- NULL for top-level blocks
  kind TEXT NOT NULL, kind_version INTEGER NOT NULL,
  slug TEXT NOT NULL, display_name TEXT NOT NULL,
  intent TEXT NOT NULL DEFAULT '',     -- text on every node (#36)
  config TEXT NOT NULL,                -- JSON, validated by kind schema
  UNIQUE (project_id, parent_id, slug)
);

CREATE TABLE edge (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  from_node TEXT NOT NULL REFERENCES node(id), from_port TEXT NOT NULL,
  to_node TEXT NOT NULL REFERENCES node(id),   to_port TEXT NOT NULL,
  config TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE field_source (
  owner_id TEXT NOT NULL,              -- node or edge id
  path TEXT NOT NULL,                  -- JSON pointer into config; ~[id] names a list item (section 5)
  source TEXT NOT NULL CHECK (source IN ('default','llm','user','agent')),
  op_id INTEGER NOT NULL REFERENCES op(id),
  rationale TEXT,
  replaced TEXT,                       -- previous value, for "reset"
  PRIMARY KEY (owner_id, path)
);

CREATE TABLE override (
  node_id TEXT NOT NULL REFERENCES node(id),
  resource_key TEXT NOT NULL, path TEXT NOT NULL,
  value TEXT NOT NULL, op_id INTEGER NOT NULL REFERENCES op(id),
  PRIMARY KEY (node_id, resource_key, path)
);

CREATE TABLE layout (                  -- presentation only, not hashed
  node_id TEXT PRIMARY KEY REFERENCES node(id),
  x REAL, y REAL, w REAL, h REAL, collapsed INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE op (                      -- append-only audit log
  id INTEGER PRIMARY KEY,
  project_id TEXT NOT NULL, change_id TEXT NOT NULL,
  actor_type TEXT NOT NULL CHECK (actor_type IN ('user','agent','llm','system')),
  actor_id TEXT, session_id TEXT,       -- actor and session timeline (#36)
  type TEXT NOT NULL, payload TEXT NOT NULL,
  base_revision INTEGER NOT NULL, result_revision INTEGER NOT NULL,
  idempotency_key TEXT, created_at TEXT NOT NULL
);

CREATE TABLE note (                    -- a node's notes thread (#36)
  id TEXT PRIMARY KEY,
  node_id TEXT NOT NULL REFERENCES node(id),
  actor_type TEXT NOT NULL CHECK (actor_type IN ('user','agent','llm','system')),
  actor_id TEXT, session_id TEXT,
  body TEXT NOT NULL, created_at TEXT NOT NULL,
  resolved INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE ink (                     -- presentation only, not hashed (#35)
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  strokes TEXT NOT NULL                -- pen stroke data; encoding open
);

CREATE TABLE llm_call (                -- why the LLM chose what it chose; one row per provider call
  id INTEGER PRIMARY KEY,
  change_id TEXT NOT NULL,             -- change IDs the call led to, comma-joined; '' if none (M3.3)
  model TEXT NOT NULL, prompt_hash TEXT NOT NULL,
  response TEXT NOT NULL, tokens_in INTEGER, tokens_out INTEGER
);

CREATE TABLE environment (
  project_id TEXT NOT NULL, name TEXT NOT NULL CHECK (name IN ('draft','prod')),
  current_generation INTEGER REFERENCES generation(id),
  PRIMARY KEY (project_id, name)
);

CREATE TABLE env_value (
  project_id TEXT NOT NULL, env TEXT NOT NULL, key TEXT NOT NULL,
  value TEXT, secret_ciphertext BLOB,  -- exactly one is set
  PRIMARY KEY (project_id, env, key)
);

CREATE TABLE generation (
  id INTEGER PRIMARY KEY,
  project_id TEXT NOT NULL, env TEXT NOT NULL, seq INTEGER NOT NULL,
  revision INTEGER NOT NULL, semantic_hash TEXT NOT NULL,
  model TEXT NOT NULL,                 -- canonical JSON snapshot
  stack_version TEXT NOT NULL,
  plan TEXT NOT NULL, status TEXT NOT NULL,
  db_snapshot_ref TEXT, git_commit TEXT,
  created_at TEXT NOT NULL, applied_at TEXT,
  result TEXT NOT NULL DEFAULT '',     -- what the apply did, in words (M5.1)
  UNIQUE (project_id, env, seq)
);

-- Reconciler cache. Rebuildable from adapter observation, so not truth.
CREATE TABLE observed_resource (
  project_id TEXT NOT NULL, env TEXT NOT NULL, resource_key TEXT NOT NULL,
  spec_hash TEXT, status TEXT, last_seen TEXT,
  PRIMARY KEY (project_id, env, resource_key)
);
```

Decision B: one generic `node` table with JSON config, not one table per
kind. Kinds change often, and a per-kind table would need a SQLite migration
for every config change. The snapshot maps 1:1 to rows. Tradeoff: SQL queries
into block internals need JSON functions. Kind schema versions plus
`Kind.Migrate` handle config evolution.

## 11. Text snapshot layout (decision #10, #22)

Deterministic: sorted keys, stable ordering by slug, LF endings, no
timestamps in content files.

```
.schematic/
  generation.yaml          # env, seq, revision, semantic hash, stack version
  blocks/
    web.yaml               # kind, intent, config, edges out, provenance as comments
    users.yaml
    data.yaml              # tables and columns inline
    nightly-report.yaml    # logic graph nodes and edges
    nightly-report/
      build-report.go      # code node source, one file per code node
  overrides.yaml
  layout.yaml              # optional, for restore only
```

Code nodes are separate files so a diff shows real code. Secrets appear as
names only. Restore (decision #22) parses the full tree, checks the semantic
hash, and replaces the model. Partial edits are rejected.

As built (M5.6, package `snapshot`):

- `snapshot.Export` is a pure function from a generation's model (its
  canonical JSON) plus metadata, layout and provenance to the file tree.
  Equal input gives equal bytes, whatever the order of nodes, edges, layout
  rows or config keys. YAML is written with `go.yaml.in/yaml/v3` nodes:
  config keys sorted, the node fields in a fixed order (`kind`,
  `kindVersion`, `id`, `slug`, `displayName`, `intent`, `config`,
  `sourceFile`, `nodes`, `edges`), JSON numbers kept as their JSON text, and
  strings YAML could misread quoted. The snapshot is generic over kinds: any
  registered kind appears with no snapshot code (M11).
- A block file holds the block, its L1 nodes nested under `nodes` (sorted by
  slug, recursively) and the edges whose consumer end is the block or one of
  its nodes. Edges name their ends by slug path (`nightly-report/build-report`)
  and keep their IDs; nodes keep their IDs, so restore gives the same
  semantic hash.
- A node whose config has `language: go` and a string `source` is a code
  node: the source goes to `blocks/<slug path>.go` byte for byte, and the
  node's `sourceFile` names it.
- Provenance: fields set by `llm`, `user` or `agent` get a `# source: ...`
  comment with the rationale; a field the YAML has no key for is listed above
  its `config`. Comments are not read back: restore starts provenance over
  as `default`.
- `generation.yaml` lists every other file with its SHA-256. Restore rejects
  a missing, extra or edited file by name, comment edits included, then
  parses the tree and compares its semantic hash with `generation.yaml`.
  `overrides.yaml` is `overrides: []`: nothing writes overrides yet, and a
  non-empty list is refused. `layout.yaml` is written when the canvas has a
  layout.
- Threat model of the digests: they catch accidental edits and name the
  file; they are not a signature. Someone who also rewrites a digest in
  `generation.yaml` can change only what the semantic hash does not cover,
  layout and comments, never what the system runs. A restore from a commit
  is protected by git's object hashes.
- History: the server commits the snapshot of every applied generation, draft
  and prod, to `<data>/history` (flag `-history`), a normal non-bare git
  repository (mode 0700, branch `main`) written with go-git, so `git log` and
  `git diff` work on it. One commit per generation, author `schematic`,
  commit time the generation's `applied_at`, and a trailer
  `Schematic-Generation: <env>/<seq>`; the commit tree is exactly the
  snapshot and the worktree matches the newest commit. The commit hash goes
  to `generation.git_commit`. One background worker writes: the apply path
  only wakes it, so a slow write never holds up an apply and a failure never
  fails one (it is logged and stored as `failed: <reason>`). The queue is
  durable: applied generations with an empty `git_commit`, read again on
  every start; a commit a crash left unrecorded is found by its trailer and
  reused only when its tree parses and its `generation.yaml` has the
  generation's env, seq and semantic hash, otherwise a new commit is
  written. Opening the history (at start and before each write) resets the
  worktree to HEAD, repairing a crash between the branch update and the
  worktree reset. Failed generations get no commit.
- `schematic restore -from <directory or commit>` (`-data`, `-history`)
  checks the whole tree, then replaces the model by difference as one change
  by the system actor (`restore`, a fresh idempotency key per invocation):
  nodes that keep their ID, kind and parent are never removed but updated in
  place (slug through a temporary slug no node uses, display name, the whole
  config by `NodeReplaceConfig`, intent), so their notes and layout stay;
  other nodes and edges are removed or added with the snapshot's IDs. The
  store validates every node and edge of the final model, kept ones too and
  even for a layout-only restore, against the complete graph
  (`Store.ApplyReplacement`) and commits only when the result has the
  generation's semantic hash, so a registry that
  normalizes a config differently leaves the model unchanged. It restores
  the model only: app data, ink and environment values stay as they are.
  The server holds an exclusive lock on its data directory
  (`schematic.lock`, flock) for its lifetime; restore takes the same lock
  and refuses while a server runs, and a server does not start during a
  restore. The draft applies the restored model on the next start and prod
  changes only when promoted.

## 12. Worked example: the week-one story

`blocks/data.yaml` after "store customers and orders" (LLM) and one user
change:

```yaml
kind: data
slug: data
config:
  tables:
    - id: 01JD0T1                    # stable
      name: customers
      columns:
        - { id: 01JD0C1, name: id, type: text, primary: true } # ULID
        - { id: 01JD0C2, name: email, type: text, unique: true }
        - { id: 01JD0C3, name: user_id, type: text, ref: users.user } # ULID
      access: { read: owner, write: owner }      # source: llm
    - id: 01JD0T2
      name: orders
      columns:
        - { id: 01JD0C4, name: id, type: text, primary: true } # ULID
        - { id: 01JD0C5, name: customer_id, type: text, ref: customers.id } # ULID
        - { id: 01JD0C6, name: amount_cents, type: integer }
        - { id: 01JD0C7, name: status, type: text, default: "'pending'" }
      access: { read: owner, write: logic-only }  # source: user
edges:
  - { to: users, capability: identity }
```

`blocks/nightly-report.yaml`:

```yaml
kind: logic
slug: nightly-report
graph:
  nodes:
    - { slug: every-night, kind: trigger.schedule, cron: "0 2 * * *", tz: UTC }
    - { slug: yesterdays-orders, kind: step.call, target: data, query: orders.created_yesterday }
    - { slug: build-report, kind: step.code, file: nightly-report/build-report.go }
    - { slug: send, kind: step.call, target: email, action: send }
  flow: [every-night, yesterdays-orders, build-report, send]
edges:
  - { to: data, capability: data-api, config: { tables: [orders], mode: read } }
  - { to: email, capability: outbound }
```

In draft, `send` reaches the capture inbox, not a real mailbox
(decision #17).

## 13. Requirements and acceptance oracles

Each requirement maps to a test the first build must include.

| ID | Requirement | Scenario | Oracle |
|---|---|---|---|
| M1 | Layout never changes semantics | Move 10 blocks | Semantic hash unchanged; no revision, plan, or generation |
| M2 | Renames keep data | Rename SQLite column `amount` to `amount_cents` | Plan uses `RENAME COLUMN` where SQLite supports it, or a data-preserving table rebuild otherwise, class safe; never drop plus add for a rename; no column data dropped |
| M3 | User and agent choices survive the LLM | LLM changes target fields whose source is `user` or `agent` | Both changes rejected as proposals; fields unchanged. An agent may overwrite an `agent` field from another session only through a normal change with a fresh `baseRevision` |
| M4 | Compile is deterministic | Compile the same snapshot and stack twice, on two machines | Byte-identical resource graph (golden test) |
| M5 | Binary upgrade changes nothing running | Upgrade binary with a newer stack | Draft and prod plans are empty until a stack upgrade is promoted |
| M6 | Edges are permissions | Logic block with no edge to `data` runs a `step.call` on it | Validation error at edit time; runtime Data API denies access and no per-edge host function exists |
| M7 | Stale writes are rejected per field | Two changes from revision 5 touch the same field | Second change rejected; non-overlapping changes both apply |
| M8 | Snapshot round-trips | Restore from the snapshot of generation N | Semantic hash equals generation N; partial edit rejected |
| M9 | Draft has no real egress | Draft code node calls an external URL directly | Guest has no direct network; call fails; permitted host-function I/O uses the in-process proxy and is recorded |
| M10 | Destructive steps are classified | Remove a SQLite `data` table that has rows | Plan step class destructive; draft and prod require confirm |
| M11 | One registry | Add a kind to the registry only | Palette, MCP tool schema, validation, and snapshot schema include it with no other edit |
| M12 | Secrets stay out | Set a secret, snapshot, call the LLM | Secret value absent from snapshot, generation, op payload, and prompts |
| M13 | Opaque frontends are never touched | LLM or agent change targets an opaque frontend's source | Validation rejects it; served static artifact content is unchanged; config stays in `/config.json` |

## 14. Open items

Resolved: logic block replaces job block (decision #23); Go code nodes
(decision #24); draft pauses at destructive steps for user confirmation
(decision #25).

Resolved: frontend modes (decision #26); Go WASM canvas UI (decision #27).
Updated by #31 to #36: in-process resources, SQLite application data, static
opaque frontends, hybrid UI, pen ink, and intent/notes/session timeline.

1. Proposed ADRs: Decision A (computed L2 with overrides) and stack version
   pinning (6.4). Both are hard to reverse once users have overrides and
   generations.
2. Go toolchain for code nodes: settled by decision #41 (bundled toolchain,
   wasip1 and wazero), built in M4.4.
3. Eject packaging after #31: open. Decision #11 names Compose; no runtime
   Docker adapter or container kind remains.
