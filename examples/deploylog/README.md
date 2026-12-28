# Deployment journal

A small internal app: a form that logs a service, version, outcome and date,
with totals and the latest 20 entries. It needs no API key or prompt. It
records deployments and deploys nothing.

## Run it

1. Build and start Schematic as described in
   [Try it without an API key](../../README.md#try-it-without-an-api-key).
   Use a new data directory. Leave the server running.
2. In a second terminal, from the root of the checkout, run:

   ```sh
   go run ./examples/deploylog
   ```

   If the editor uses another port, add it, for example `-port 9080`.

The command sends one normal change to the editor on this computer. It
refuses a workspace that has, or once had, any blocks. It does not publish.
Run it alone: do not edit the workspace in the browser or start a second run
until it finishes. The empty check does not lock the workspace.

## Preview, publish and log

1. Open the editor. The canvas shows **Deployments** connected to **Journal**.
2. Open **Apps → Preview** and log a test deployment. The totals and the
   history change.
3. Choose **Publish**, review the plan and confirm **Publish**. Open
   **Apps → Live**. The live journal is empty: test entries stay in draft.
4. Log a deployment on the live page.
5. To inspect the stored rows, select **Journal** on the canvas. Under
   **View rows**, choose **Live** and `deployments`, then **View rows**.

Anyone who can open the page can add entries and read the history. Do not
log secrets. Read the [operating limits](../../README.md#operating-limits)
before you share it.

## Add an optional note

Change the app and keep its history. Make these edits in order on the canvas.

1. Select **Journal**. Under the `deployments` table, use **Add column**: name
   it `note`, set the type to `text` and leave **Nullable** on. Old entries
   have no note.
2. Select **Deployments**. Under **Triggers and steps**, open **Check entry**
   and add this to the end of the expression:

   ```text
   && len(trigger.form.note ?? "") <= 200
   ```

3. Open **Save entry** the same way and replace the input with:

   ```text
   {"values": {
     "service": "=trim(trigger.form.service)",
     "version": "=trim(trigger.form.version)",
     "outcome": "=trigger.form.outcome",
     "deployed_on": "=trigger.form.deployed_on",
     "note": "=trigger.form.note"
   }}
   ```

4. Open **Write page parts**. It has three fields. In `rows`, find `.outcome`
   and add a comma and this after it:

   ```text
   .note
   ```

   Replace `extra`, which is empty text (`''`), with a form field:

   ```text
   '<label for="note">Note (optional)</label><input id="note" name="note" maxlength="200" autocomplete="off">'
   ```

   In `columns`, add this after `<th>Outcome</th>`, inside the quotes:

   ```text
   <th>Note</th>
   ```

Check Preview. Your test entries are still there, with an empty note. Publish
again and open Live: the entry you logged before this change is still there
too. Log another one with a note.

The history assumes that entries are never deleted. If you add a way to
delete them, change **Read latest** as well.

## Test it

```sh
go test ./examples/deploylog/...
```

The test starts a temporary server on free local ports and removes it.
