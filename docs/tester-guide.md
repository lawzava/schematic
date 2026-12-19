# Tester guide

**On your own computer:** Start the [local binary](install.md#builder-access)
and open the editor URL it prints. No invite is needed. Skip to
[Try a waitlist or poll](#try-a-waitlist-or-poll).

**On a server:** Open the private editor link from your operator. Choose **Use invite code**,
enter the one-time code and choose **Create passkey**. Follow the browser
prompts. The code expires after 15 minutes. Ask for a new one if needed.
Next time, choose **Sign in with passkey**. Check the workspace name in
the tab and header before you edit.

Under **More → Account**, choose **Add another passkey** to save a backup
on another device or **Sign out** to end this session. If you lose all
passkeys, contact the operator. They must verify your identity before
issuing a recovery code. This revokes all old passkeys and sessions, not
your work. Keep editor and preview links private. You can build, preview
and publish without an API key or any software installation.

## Try a waitlist or poll

1. On a blank canvas, choose **Waitlist · collect emails**, enter a heading
   and choose **Create waitlist**. For a poll, choose **Poll · yes or no**,
   enter a question and choose **Create poll**. If you dismissed the form,
   use **Choose a starter**.
2. Open **Apps → Preview**. Submit a test signup or vote. The poll shows
   totals. The waitlist does not show the list of addresses to visitors.
3. For the waitlist, select **Responses** on the canvas. Under **View rows
   · read only**, select **Draft · test data** and `signups`, then choose
   **View rows**. Keep personal data out of screenshots and feedback.
4. Select **Waitlist** or **Poll**. Under **Page text**, change the heading
   or question using plain text (1 to 120 characters). Choose **Save to
   Draft** and reopen the preview. **Discard** cancels an unsaved edit.
   Saving does not update the live page or clear existing rows.
5. Choose **Publish**. Review the changes, then confirm **Publish**.
   Open **Apps → Live** and test the live page. Draft rows do not go live.
   To read live signups, go back to **Responses**, choose **Live**
   and **View rows**.
6. Use **Copy live link** only for the intended audience. Live means the
   published version, not necessarily public. A local link works only on
   this device. If a link is local, missing or inaccessible, ask the
   operator to check routing. Don't substitute a preview link.

Use test addresses. The waitlist accepts repeated addresses and does not
verify ownership. Each submission adds a row. Closing the page does not
erase it. Refreshing Draft data can copy live addresses into Draft.
Publishing and rolling back take snapshots of the live database. Rollback
changes the configuration, not the data. See steps 11 to 13 below.

## Longer walkthrough

Use a separate test workspace for this exercise. You build a small system:
customers
and orders, and a nightly report that emails yesterday's orders. You run it
in draft, publish it to prod, refresh draft data, roll back, and look at the
snapshot history. Each step says what you should see. When something looks
different, send feedback (see [Feedback](#feedback)).

## Devices

Do the whole story once on the PC. Stop there in local mode. To test
multiple devices, use a passkey-protected server with HTTPS, not port
forwarding from local mode. Repeat steps 1, 2 and 9 to 12 on the
tablet and on the phone. They share the same model, so blocks that you add
on one device appear on the others.

| Device | Input | Also check |
|---|---|---|
| PC | Mouse and keyboard | Wheel zoom, drag to pan, keyboard in forms |
| Tablet | Pen and touch | Pen ink and the eraser, touch pan and pinch zoom, the pen does not pan |
| Phone | Touch | The toolbar and the inspector fit the screen, and every button is easy to hit |

Automation cannot test pen input, latency, or how touch feels. Your notes
on those are the most useful feedback.

Blocks that a prompt, an agent or the API adds without a position go in two
columns, on every device. On a phone the canvas then shows both columns
whole at a readable size, and you swipe up or down for more rows, never
sideways. On the PC the same blocks form a narrow stack; drag them where you
want them. Blocks that already have a position keep it, also blocks placed
before this change, so an older system can still be wider than a phone.

## Walkthrough

### 1. Open the canvas

Open the editor address in a browser.

You should see a hand-drawn canvas. The toolbar shows Select, Hand, Add,
Link, Pen, Erase and Note. The top bar includes **Apps**, **Publish** and
**More**. Open **More** for **Captures**, **Environment** and **Clean**.
**Clean** changes only the look. **Timeline** and **Feedback** move into
**More** on narrow screens.

- `connected` means the page is connected to the server.
- The draft status button shows how the draft applies:
  `Draft · pending`, then `Draft · applied`. `Draft · partial` means some
  blocks are incomplete and everything else applied; `Draft · confirm` means
  destructive changes wait for you; `Draft · failed` means a change did not
  apply. Choose the chip to see each block that is not applied and why;
  choose a line to select that block. When everything applied, it says
  "Everything in the draft is applied."
- `Live · none` means nothing has been published yet. Prod is the live
  environment. Some messages call publishing a promotion.

### 2. Draw blocks

1. Choose **Add**. The **Add a block** palette lists the block kinds. Add a
   Data block, a Logic block, a Users block and an Integration block. The
   palette closes after each block it adds: choose **Add** again for the
   next one. A new block goes to a free place near the middle of the
   canvas, clear of the other blocks and, when there is room, of the
   connections and their labels. It stays inside the width that the screen
   shows, so on a phone it is never half off the side. An Integration block starts as an HTTP API
   integration (`http-api`); the email report of step 7 needs an email
   integration, so set its **Preset** to `email` or let the LLM add one.
2. Drag blocks to arrange them. Moving blocks changes only the layout. It
   makes no new revision, plan or generation, and the draft does not apply
   again (oracle M1).
3. Select a block. The inspector opens with its Intent, its configuration
   and its Notes. On a phone, tap the block: dragging it only moves it, and
   closing the inspector brings the canvas back to where it was. Write an intent, for example "Customers and their
   orders", and add a note with **Add note**.
4. Choose **Link** and connect two ports, for example the logic block to
   the data block. You should see the edge. A connection that the kinds do
   not allow is refused with a message. A connection to a data block first
   shows what it grants, for example "Logic may read and write every table
   in Data, also tables added later.", with **Tables** and **Access**
   (read and write is preselected). Choose **Connect**.
5. With **Select**, click or tap an edge. It turns blue and the inspector
   shows it as "Logic → Data", with what it grants. Change **Tables** or
   **Access** and choose **Save**. A frontend can write through the Data API
   only while its edge grants write.
6. To remove something, select a block or an edge and choose **Delete
   block…** or **Disconnect…** at the bottom of the inspector. On the PC,
   Delete or Backspace on the canvas does the same. The confirmation names
   what goes with it: the connections and inner steps of a block, and the
   tables of a data block. Removing tables is destructive: the status shows
   `Draft · confirm`, and no table is dropped until you confirm (oracle
   M10). The dialog names the block and lists every change that confirming
   applies, and its red button says what it does, for example **Drop 2
   tables**. When the same change also stops something, such as a
   schedule, the dialog lists that too and the button reads **Apply plan
   and drop 2 tables**.
7. On the tablet, choose **Pen** and circle a group of blocks. The stroke
   follows the pen without lag and stays after you lift the pen. **Erase**
   removes it. Ink never changes the model. If ink cannot be saved, the
   strokes turn red and a message says so: "Ink not saved. Red strokes are
   only on this device."

### 3. Check prompt availability

Only the operator can enable OpenAI prompts. If the prompt bar is absent,
you can still edit by hand. Use the waitlist or poll walkthrough above
to test publishing without prompts.

### 4. Check the workspace allowance

The operator limits calls per UTC day, not dollars. One prompt can use
several calls. If the allowance runs out, keep editing manually or try
again after midnight UTC. Never send a key or paste secrets into a prompt.

### 5. Prompt the model

Type `store customers and orders` in the prompt bar and choose **Send**.

You should see the result with the LLM's rationale. The data block gets a
`customers` table and an `orders` table, and the timeline shows the change
attributed to the in-app LLM. Next, change one of those fields yourself in
the inspector. Then ask the LLM to change it back. Your change wins: the
LLM's edit comes back as a proposal that you can accept or dismiss (oracle
M3). The proposal lists only the values that differ, by name, each on its
own line: the name in bold, then the current value, an arrow, the proposed
value, and whose choice the current value is, for example
`store: tables › customers › columns › name › name "name" → "full_name" (your choice)`.
A whole column or table the proposal adds or removes reads as a sentence,
for example `store: orders  remove column status`. After **Accept** the
headline says "1 proposal accepted."; the draft chip then shows whether the
draft applied it or waits for you to confirm a destructive change. After
**Dismiss**, "1 proposal dismissed.". This also works after a reload. The
model's text from that prompt is then captioned "The model's note when it
finished:", because it describes the state before you decided.

Your choice pins only the field you changed. After you rename one column,
the LLM can still add another column or table to the same block: with the
fake model, `demo: add a column` adds a `status` column to `orders` and it
applies directly. In the inspector the renamed field's chip shows `user` and
the new column's fields show `llm`. Only a change to your renamed field, or
to a column you removed, comes back as a proposal.

### 6. Add data

In the data block's inspector, use **Add table** and **Add column**. For
example, add `amount_cents` (integer) to `orders`. A new column starts with
**Nullable** on, so the plan adds it in place. A column with Nullable off
needs a **Default** when the table has rows; without one the data block
fails and asks for a default. Type the default as plain text: for a text
column, `unknown` is saved as the SQL text `'unknown'`; a number column
takes a number, a boolean column `true` or `false`, and `NULL` means no
value. A value the column cannot take is refused under the field. Rename a
column. A rename keeps its data, and the plan never drops and re-adds the
column (oracle M2).

Table names are shared by every data block of the project (all tables live
in one database). A table name that another data block already uses, in
any letter case, is refused when you type it, and the message names that
block.

You should see `Draft · pending`, then `Draft · applied`. Removing a table
that has rows is destructive: the status shows `Draft · confirm`,
and nothing is removed until you confirm (oracle M10).

A new table has no column until you add one. Until then the status shows
`Draft · partial`, and the data block's status line shows
`Incomplete: Table "customers" needs a column.` The rest of the draft still
applies, and blocks connected to the data block reach its complete tables.
A new Frontend without a source shows
`Incomplete: Frontend needs a source: ...` in the same way. Publish refuses
a draft with an incomplete block: the dialog reads "Cannot promote to prod"
and names each one. Removing every column of a table that exists is
different: the data block fails, and the table and its rows stay, but the
Data API does not serve it until it has a column again.

### 7. Add logic and a code node

Prompt: `every night at 02:00 UTC, build a report of yesterday's orders in
Go and email it`. If the email integration block is not there yet, ask for
it in the same prompt.

The LLM adds a schedule trigger, a call to the data block, a Go code step
and a send step inside the logic block. It also adds the edges that they
need. Select the logic block. Under **Triggers and steps**, open a step
to inspect or edit its configuration. Choose **Back to logic** to return.
Renaming a route does not update links in your HTML or redirect headers.
You can also read the "Applied" list in the prompt result. Each step has its own
line there, for example `Add step.code block "build-report" in
"nightly-report"`. If the headline says the model ran out of turns or
time, the changes it made so far stay applied and are listed; send
`continue` and it finishes the same request. Changes the model asked for
that were not valid are listed under "Refused" with the reason, and the
headline counts them. A Go code step builds after the change applies: the
chip shows `Draft · pending` and the logic block's status line reads
`Pending: Building step build-report.` until the build ends. The first
build on a new data directory can take about 15 seconds; later ones take
about a second or less. Then you should see `Draft · applied`.

A Go build error fails the draft with the file and the line. The chip shows
`Draft · failed`, and the logic block's status line (in its inspector, and
in the list that the chip opens) reads, for example,
`Failed: Step build-report does not build: node.go:5:6: func main is not allowed: declare func Run(ctx schematic.Ctx, in T) (U, error) instead; the runtime calls Run`.
`node.go` is the step's source; the numbers are its line and column. The
other blocks still apply. The failed step does not run an older version:
until it builds, each run of the block fails with the same message. Publish
refuses the draft and names the block. When the server cannot build right
now (for example many builds wait at once), the block reads
`Pending: Building step build-report. The build service is busy; retrying.`
and the build is tried again for up to three minutes. If it still cannot
build, the block reads `Failed: Step build-report could not be built right
now (...). This is not an error in the code: change anything in the draft to
build it again.`, and Publish says "The code could not be built right now.
Try again." To repair a build error, send a prompt that
quotes the message, for example `fix build-report: <message>`; when the
fix builds, the chip shows `Draft · applied`.

A step that calls a block without an edge is refused when you edit, not
when it runs (oracle M6). The refusal names the edge to add. Removing an
edge that a step still uses is refused too. Renaming a block that a step
calls is allowed, and the step keeps working: for example, rename the data
block's slug in its inspector, and the next run still loads the orders.
The step stores the block's ID next to its `target`. A step saved by an
older version still breaks on a rename until it is edited once.

To see a run without waiting for 02:00, ask the LLM to run the schedule
every five minutes. Afterwards, ask it to switch back. With the scripted
fake model (`-fake-llm`, for local tests only) that prompt changes nothing:
open the schedule trigger in the inspector and set `cron` to `*/5 * * * *`.
Restore `0 2 * * *` afterwards. The scripted example expects `created_at`
values in UTC starting with `YYYY-MM-DD`. Its Go step counts all matching
orders for the previous UTC day, not just the first page.

Select the logic block and scroll the inspector to **Runs**. It lists the
draft runs of the block (prod runs follow after the first promote, see
step 10), the run that finished last first: OK, Failed, Timed out or "Rejected (queue full)", the trigger,
when the run finished, when it started in your local time, and how long it
took. Runs can overlap, so a slow run that started earlier can be listed
above a fast one that started later. The list updates by
itself while the inspector is open, and **Refresh** reloads it. Before the
first run it says "No runs yet."

### 8. Run in draft

The draft applies by itself after each change. The draft never delivers
email: every message lands in the capture inbox. Outbound HTTP requests are
recorded and not sent. The one exception is hosts that the server allows
with `-draft-egress-allow`, for example a provider's test-mode API. Requests
to those hosts are really sent, and they are still recorded. Code nodes have
no direct network either way (oracle M9).

If your system has a frontend block, the draft serves it at
`/draft/<block>/` on the served-system port (8081 by default).

When a run fails, the logic block gets a red "Last run failed" tab on its
bottom edge. This is not the plan status dot in the top right corner: the
dot says whether the draft applied, the tab says that the run of the block
that finished last failed. In the inspector's **Runs** list, the failed run
says which step failed and shows the stored error text, which you can
select and copy. A very long error is stored cut short and ends with "…". For example, a send step to an email integration without a sender
fails with "the message has no from address". Fix the cause, then wait for
the next run (or ask the LLM to run it sooner). The tab goes away when a
later run succeeds. A failed prod run reads differently (step 10).

To add a frontend from a zip: build your site so that `index.html` is at
the top of the zip. Choose **Add**, add a **Frontend** block and select
it. Under **Source** in the inspector, choose **Upload zip** and pick the
file. The line next to the button says `Uploading...`, then
`Uploaded <id> (<size>). The source names it.` The button is there for every source: an upload replaces
a git or release source with the zip.
The source becomes `{"type":"zip","upload":"<id>"}`, and the Timeline
lists the change as yours. You should see `Draft · applied`. Then open
`/draft/<block>/` on the served-system port. The page reads its settings
from `/draft/<block>/config.json`. Uploading the same file again gives the
same ID.

If the source changes while the file uploads, nothing is overwritten. A
change from another tab or an agent makes the field ask **Apply mine** or
**Discard mine**. Text that you type into the field during the upload
wins, and the line says the zip was not used.

A zip is limited to 64 MB by default (`-max-upload-mb`). A file that is
not a zip is refused at once, and so is a zip with more than 10,000
files. A zip with links or paths outside the site fails the draft with
the reason. MCP has no upload
tool: uploads go through the canvas or the HTTP endpoint
`POST /api/projects/<project>/artifacts` (see the
[block catalog](block-catalog-and-model.md), section 3.2).

### 9. Check captures

Open **More → Captures**. The list shows one row per captured item, with All,
Email and Requests filters. The report email from step 7 is a row marked
Email, with its subject. Choose the row to open it. The subject is the
heading of the detail. Below it, the detail says "Captured, not delivered"
and lists From, To and the body.
**Back to list** returns to the list. If the email is not there, select the
logic block and look at **Runs**: a failed run says why nothing was sent.

### 10. Publish

Choose **Publish**. Review the steps in "Publish your draft?" and confirm
**Publish**. A destructive step needs its own confirmation in prod too.
After the first successful publication, look for `Live · v1`.
Prod email goes out only when the server has a mail server set up
([install.md](install.md#prod-email)). Otherwise it fails and is not
captured.

Prod runs its own logic: schedules fire in prod too, and an HTTP trigger
answers at `/prod/<block>/<path>` on the served-system port. To see prod
runs, select the logic block and scroll to **Runs**. After the first promote
the section has a **Draft** / **Prod** switch; it starts on Draft. Choose
**Prod** to list the prod runs of the block, with the same rows as draft;
the line above the list says "Prod runs. Updated ...". The list updates by
itself while it is open. Prod run records stay in memory, like draft ones:
the last 100 per block, gone after a restart.

A prod run shows its error text as written, like a draft run. The platform's
own errors never hold a secret. The text that your Go code returns or
panics with is shown as is, so do not put user data into error messages:
anyone who can open the editor can read them.

When the latest prod run of a block fails, for example a prod email
without a mail server, the block's tab reads "Last prod run failed". It wins
over a failed draft run, so a failing nightly prod job is never hidden by
the draft. Fix the cause, promote again and wait for the next prod run: the
tab goes away when a later prod run succeeds (it then shows "Last run
failed" only if the latest draft run failed). A prod error never shows a
secret value; it names the credential or the host instead.

### 11. Refresh draft data

Open **More → Environment**. Under the text "Draft data is a copy of prod,
refreshed only when you ask.", choose **Refresh draft data from prod**.
Before the first promote, the dialog says: "Promote first;
draft data starts empty." After a promote, confirm the refresh, and
you should see "Draft data is now a copy of prod generation 1." Draft users
are kept, because users are not copied. Prod values and secrets are never
copied.

### 12. Roll back

Change something, for example add a column, and promote again. Prod now
runs generation 2. Choose the Live chip. The Prod dialog opens, and its
Generations list shows the recent prod generations. On generation 1, choose
**Roll back to this generation**.

You should see the plan "Roll back to generation 1 · new generation 3".
After you choose **Roll back**, prod runs generation 3 with the configuration of
generation 1. Rollback changes configuration. It plans against the current
data and does not restore old data.

### 13. Snapshot history

In the Prod dialog (the Live chip), each generation row that has a
pre-promote snapshot shows "Database snapshot taken before it applied, for
manual recovery only:" and a path. Below the Generations list, it shows how
many snapshots are on disk and their size. The newest 10 snapshots and the
current generation's snapshot are kept.

On the server, every applied generation is also one commit of text snapshot
files in `<data>/history`:

```
git -C ./data/history log --oneline
```

You should see one commit per applied generation, draft and prod. Each
edit that ends in `Draft · applied` is one draft generation (a quick burst
of edits is one), so it adds a commit; moving blocks adds none. The
history is read-only output: do not edit it or commit to it.

## Feedback

The **Feedback** button sends a bundle to the server you are testing on.
The bundle is stored there under `<data>/feedback/<id>/` and goes nowhere
else. A bundle holds:

- your note (required);
- a screenshot of the canvas, with any markup that you draw after you choose
  **Mark up canvas** in the Feedback dialog ("Draw your markup, then reopen
  Feedback to attach it");
- UI state: the app version, the model revision, block IDs and positions,
  the camera, the selected block, which panels are open, the active tool,
  the last notice, recent errors, the pointer types seen, the last pen
  pressure, and the first-frame time;
- device details: the browser's user-agent string, the viewport size, the
  pixel ratio, the touch point count, and the pointer types.

On a self-hosted installation, the operator controls these bundles.
Do not post a raw bundle. Reproduce problems with synthetic data before
sharing a note or screenshot. Report security issues privately.

## Report your usage

`schematic report` prints local counts: promotions, rollbacks, stack
upgrades, schema changes, draft applies, and edits by surface and by actor
type, with first and last activity dates. It holds counts and dates only, and it sends
nothing anywhere. It works while the server runs.

```
# the plain binary (replace ./data if you chose a custom directory)
./schematic report -data ./data
# the container
docker exec schematic /schematic report
# from a date, as JSON
./schematic report -data ./data -since 2026-11-01 -json
```

If you choose to share a report, review the counts and dates first and
send them privately. Do not send the data directory.

## What not to share

Treat issues as public. Do not put these in a note, an issue, or a
screenshot:

- secrets: invite codes, passkey details, API keys, tokens and `secret.key`;
- addresses: IP addresses, tailnet or host names, and server URLs;
- people: email addresses, names, or real customer data from app tables or
  captured email;
- devices: the browser's user-agent string or the device model;
- a copy of the data directory, which holds all of the above. Describe the
  problem and let the maintainer ask for more.

Before you attach a screenshot, check that it shows only the canvas, with no
notifications, other tabs, or other apps.
