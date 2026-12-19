# Installing schematic

Schematic is one Go binary. It runs everything in-process: the editor and
API, SQLite app data per environment, embedded Caddy for the served system,
and Go code nodes in wazero (decision #31). You can run it as a container or
as a plain binary. Either way, all state lives in one data directory.

Each workspace has one builder. On a trusted computer, start a new local
workspace without an account. For a server, container or shared computer,
[create a passkey](#builder-access). No API key or hosting platform is
required to edit, preview or publish. See the [tester guide](tester-guide.md).

Keep listeners private. The builder controls all workspace data and
publishing. For remote use, configure [HTTPS and separate DNS names](#hosted-pilot)
before enrollment. Passkeys depend on the editor hostname.

## Requirements

- Recommended: Linux, which is where the server is tested and deployed.
  macOS works for local use.
- The server and `schematic restore` lock the data directory with `flock`.
  That lock is built for Linux, macOS, FreeBSD, NetBSD, OpenBSD and
  DragonFly BSD. On any other host, both refuse to run.
- A current browser with Go WASM and Fetch Metadata support. Protected
  workspaces also need passkey support.
- For the container: Docker or another OCI runtime that builds a Dockerfile.
  The image bundles a Go toolchain for code nodes.
- For a release download: nothing to build. Code nodes still need a Go
  toolchain on the machine (see [Download a release](#download-a-release)).
- For the plain binary: Go 1.27 or newer to build it. The same Go toolchain
  builds code nodes at run time. The server looks for `-go`, then
  `$GOROOT/bin/go`, then `go` on `PATH`. No git binary is needed. The history
  is written with a pure-Go git library.
- Disk space for the data directory. It grows with app data, pre-promote
  snapshots (the newest 10 per environment are kept), and the code build
  cache.

## Download a release

If the repository has no releases yet, [build from source](#run-the-plain-binary).
The release tool produces one archive per platform with the canvas UI
built in and a `SHA256SUMS` file.
Each new archive includes the install, tester, agent and
[private pilot](../deploy/coolify/pilot.md) guides. To run the
pilot generator (`tools/pilot`)
or build the container, use a checkout of the matching release tag,
not the binary archive.

The archive also includes `OFL.txt`, the license and copyright notice for
the embedded Gaegu font. Keep that notice with the binary when redistributing it.

| Platform | Archive |
|---|---|
| Linux, x86-64 | `schematic_<version>_linux_amd64.tar.gz` |
| Linux, ARM64 | `schematic_<version>_linux_arm64.tar.gz` |
| macOS, Apple silicon | `schematic_<version>_darwin_arm64.tar.gz` |
| macOS, Intel | `schematic_<version>_darwin_amd64.tar.gz` |

Download your archive and `SHA256SUMS` into one directory, then check the
archive against the file before you unpack it.

On Linux:

```
sha256sum -c --ignore-missing SHA256SUMS
```

On macOS:

```
shasum -a 256 -c --ignore-missing SHA256SUMS
```

The check prints the archive name with `OK`. If the check fails, do not
run the archive. Download it again.

Unpack it in a private folder. These instructions require a build with
`-auth` support. For v0.1.2 use the guide for that version.

```
tar -xzf schematic_<version>_linux_amd64.tar.gz
cd schematic_<version>_linux_amd64
./schematic
```

Open `http://localhost:8080/` if needed. Read [local access](#builder-access)
before changing settings. `./schematic` takes the same
[flags](#flags) as a binary you build yourself. The binary is not signed.
Checksums detect corruption, not who produced the file. If you cannot
verify its source, build from reviewed source instead.

- Code nodes still need a Go toolchain on the machine, Go 1.27 or newer.
  The release holds no toolchain. The server looks for `-go`, then
  `$GOROOT/bin/go`, then `go` on `PATH`.
- Windows cannot run the server or restore. Use the Linux container.

## Run the container

From the repository root:

```
docker build --build-arg VERSION=$(git rev-parse --short=12 HEAD) -t schematic .
docker run -d --name schematic \
  -p 127.0.0.1:8080:8080 -p 127.0.0.1:8081:8081 \
  -v schematic-data:/data schematic
```

Open `http://localhost:8080/` and [enroll](#builder-access).

- Port 8080 serves the editor and the API. Port 8081 serves the system you
  build: the draft at `/draft/<block>/` and prod at `/prod/<block>/`.
- `/data` is a volume. Deleting the volume deletes the system.
- The image runs as a non-root user, and it has no shell. Its health check
  is the bundled `/healthcheck` binary. That binary asks `/api/health` and
  wants a 200 answer with `"status":"ok"`.
- Pass flags after the image name, or set them as `SCHEMATIC_*` environment
  variables, for example `-e SCHEMATIC_PROD_SMTP=<mail-host>:587`.

`deploy/coolify/compose.yaml` is the founder's preview deployment. It keeps
`/data` in a named volume, checks `/api/health`, and binds both ports to the
address in `SCHEMATIC_BIND` (loopback by default). It is not part of the
product.

## Run the plain binary

Build the canvas UI into the embed directory, then build the server:

```
go run gioui.org/cmd/gogio@v0.10.3 -target js -name schematic -ldflags="-s -w" -o webui/dist ./ui
go run ./tools/compress webui/dist
go build -trimpath -o schematic ./cmd/schematic
./schematic -auth local -data "$HOME/.schematic-demo"
```

Open `http://localhost:8080/` if needed. Keep data outside the checkout.
A plain `go build` without the UI step also
works, but then the binary serves a placeholder page instead of the canvas.
The UI build overwrites the tracked placeholder `webui/dist/index.html`, so
the binary's build version ends in `-dirty` while that file is changed. Run
`git checkout webui/dist/index.html` to get it back.

`/api/health` and the canvas show the build version. A release binary
reports its tag, which the release tool stamps with
`-ldflags "-s -w -X main.version=v0.1.0"`. Without that flag, a build
reports the git commit that the Go toolchain recorded (with `-dirty` when
files were changed), and `dev` when it recorded none: `go run`, a source
tree without git, or `-buildvcs=false`. To give your own build a version:

```
go build -trimpath -ldflags "-X main.version=v0.1.0-local" -o schematic ./cmd/schematic
```

`go run ./tools/dev` is the developer loop instead. It rebuilds the UI and
the server and serves the UI from disk. In another terminal run
`go run ./cmd/schematic invite -data .dev/data` from the repository root.

## Builder access

**Local, one trusted computer.** Start `./schematic` without flags or
server environment settings. It listens only on loopback, prints the URL
and tries to open a desktop browser. Reuse the same working directory
to reopen `./data`. Start with a new or empty directory. A protected or
legacy workspace cannot switch to local mode.

Any user or program on this computer can control a local workspace.
Do not use a proxy, tunnel, port forwarding or a shared machine. Stop
the server with Ctrl+C. Local mode does not change MCP token checks or
access to published apps.

For custom data, prompts or ports, choose local access explicitly:

```
./schematic -auth local -data ./data -addr 127.0.0.1:9080 -apps-addr 127.0.0.1:9081
```

Use distinct ports other than 80 on IPv4 or IPv6 loopback. Custom browser
origins and hosted, pilot and guest settings are incompatible with local mode.

**Passkeys.** For a new protected workspace or an existing passkey setup,
run `./schematic -auth passkey` with the correct data directory. Keep any
existing hostname and listener settings. The standard container and
configured server commands without `-auth` require passkeys.

To **permanently convert** a local workspace, stop the server. Run
`./schematic invite -data ./data` once, using your actual data directory.
Start `./schematic -auth passkey -data ./data` and enroll with that code.
The invite itself disables local access, even if the code expires. Issue
another invite if needed. Back up the directory before converting.

The local defaults are `http://localhost:8080` (editor),
`http://preview.localhost:8081` (private draft) and
`http://live.localhost:8081` (production). Use the exact names, not an IP.
The [Coolify preview Compose file](../deploy/coolify/compose.yaml) maps
those ports to 7480 and 7481 respectively. Use **Apps** for app links.

For first enrollment without a code, verify the intended builder and
workspace. With the protected server running, use
another terminal on the server host. Run **one** command as the service
user against the same directory or inside the named container:

```
./schematic invite -data ./data
```

```
docker exec schematic /schematic invite -data /data
```

Give the builder the editor address and code privately. Do not put codes in
URLs, tickets or logs. A code works once for 15 minutes. Reissue it with
`invite` if it expires before enrollment. This replaces any outstanding
code but cannot replace an enrolled builder.

Choose **Use invite code**, enter the code, choose **Create passkey** and
follow the browser prompts. Return with **Sign in with passkey**.
Under **More → Account**, choose **Add another passkey** for a backup or
**Sign out** to end this session.

**Lost all passkeys?** The operator must first verify the builder's identity
outside Schematic and confirm the workspace. Only then run one of:

```
./schematic recover -data ./data -confirm-identity
```

```
docker exec schematic /schematic recover -data /data -confirm-identity
```

Recovery invalidates all prior builder access, including passkeys, active
editor and preview sessions and outstanding codes. Deliver the fresh code
privately and enroll again. Workspace data stays in place. Rotate any
separate agent token independently if access may have been compromised.

## Optional prompts and agents

Set these in the server environment and restart. Inject secrets through
the service manager, not the editor, shell history or a tracked file.

- `SCHEMATIC_OPENAI_API_KEY`: operator-owned OpenAI API key. Without it
  prompts are off. Manual editing, Preview and Publish still work.
- `SCHEMATIC_OPENAI_MODEL=gpt-5.4-mini` is the default.
- `SCHEMATIC_OPENAI_DAILY_CALLS=100` is the default hard cap per workspace
  per UTC day. It limits calls, not dollars. A prompt can make multiple
  calls. Invalid or nonpositive limits disable spending. Set separate
  billing controls with OpenAI.
- `SCHEMATIC_MCP_TOKEN`: optional independent [agent access](agents.md).
  Leave unset to disable MCP. Never use an invite code as a token.

### Flags

Each flag can also be set with its environment variable. The flag wins.
Flags take one dash or two: `-prod-smtp` and `--prod-smtp` are the same.

| Flag | Environment | Default | What it sets |
|---|---|---|---|
| `-auth` | `SCHEMATIC_AUTH` | local for bare startup, otherwise passkey | `local` or `passkey` |
| `-addr` | `SCHEMATIC_ADDR` | loopback port 8080 for bare startup or explicit auth, otherwise `:8080` | Editor and API listen address |
| `-data` | `SCHEMATIC_DATA` | `./data` | Data directory |
| `-project-name` | `SCHEMATIC_PROJECT_NAME` | `My system` | Name on first creation only. Use 1 to 80 printable Unicode characters, not just spaces. |
| `-hosted` | `SCHEMATIC_HOSTED` | `false` | Require passkeys and the [pilot settings](#hosted-pilot). |
| `-apps-addr` | `SCHEMATIC_APPS_ADDR` | loopback port 8081 for bare startup or explicit auth, otherwise `:8081` | Preview address, also routes live by Host unless split |
| `-prod-addr` | `SCHEMATIC_PROD_ADDR` | off | Additional prod-only address. Requires an enabled apps listener and must not overlap the apps or editor listener. |
| `-apps-url` | `SCHEMATIC_PREVIEW_ORIGIN` | local | Browser origin for private apps |
| `-prod-url` | `SCHEMATIC_LIVE_ORIGIN` | local | Browser origin for prod |
| `-history` | `SCHEMATIC_HISTORY` | `<data>/history` | Git repository of generation text snapshots |
| `-go` | `SCHEMATIC_GO` | `$GOROOT/bin/go`, then `PATH` | Go command that builds code nodes |
| `-go-cache` | `SCHEMATIC_GOCACHE` | `<data>/code/gocache` | Go build cache for code nodes |
| `-draft-egress-allow` | `SCHEMATIC_DRAFT_EGRESS_ALLOW` | none | Hosts that draft requests may really reach, comma-separated |
| `-prod-smtp` | `SCHEMATIC_PROD_SMTP` | none | Mail server (`host:port`) for prod email |
| `-prod-smtp-user` | `SCHEMATIC_PROD_SMTP_USER` | none | Login for that mail server |
| `-max-upload-mb` | `SCHEMATIC_MAX_UPLOAD_MB` | `64` | Largest frontend zip upload or release download, in MB (1 to 512) |
| `-ui-dir` | `SCHEMATIC_UI_DIR` | embedded UI | Serve the UI from a directory |
| `-fake-llm` | `SCHEMATIC_FAKE_LLM` | off | Scripted fake model, for development only |

Set `SCHEMATIC_EDITOR_ORIGIN` for the editor browser origin. See also
`schematic invite`, `schematic recover`, [`schematic report`](../README.md#local-report)
and [`schematic restore`](#restore-disaster-recovery-only).

## Shared invitation links

On a hosted installation with a guest pool, open **More → Invitations**
or **Invitations** on the starter screen. Name a link, choose a use limit
(`0` means all available spaces) and an expiry of 1 to 30 days. Choose
**Create link** and copy it before closing. The server keeps a digest,
so you cannot retrieve the original link later. Share it privately.

Each person opens the same link, enters a display name and chooses
**Join workspace**, then **Create passkey**. Bookmark the new workspace
address. It is separate from the address that issued the invitation.
No one needs access to the operator's project. Opening a link alone
doesn't take a space. Joining reserves one, even if enrollment is
interrupted. Retry in the same browser with the same active link. If the
link expires or is revoked before enrollment finishes, the reservation
stays assigned. Retire that unused workspace rather than reusing its data.
A new browser profile can take another space. Names are self-reported, not
proof of identity. This is for trusted groups, not open signup.

**Refresh** shows the roster. **Revoke** closes the link to new joins;
it doesn't terminate existing access. To stop an individual, check the
workspace address, then choose **Suspend**. This blocks the editor,
preview and live app. **Resume** permits access again. **Retire** is
permanent. It blocks access without deleting data or returning that
workspace to the pool. Handle backups and disposal separately.

### Configure the pool

Use the [hosted setup](#hosted-pilot) below for the operator and each
guest. Each space needs its own isolated installation, volume and three
unique HTTPS names. Prepare capacity before sharing. The operator assigns
ready installations automatically; it cannot start containers or allocate
more machines. Never give it a container socket or deployment credentials.

1. On each **fresh** hosted guest, set `SCHEMATIC_OPERATOR_ORIGIN` to the
   operator's editor origin, for example `https://studio.example.test`.
   Set `SCHEMATIC_GUEST_TOKEN` to a different cryptographically random
   secret per guest (32 random bytes, unpadded base64url). Start with an
   empty data directory. Do not convert an existing project. Guest mode
   disables MCP. Set a provider key and an explicit daily ceiling only
   if you intend to fund requests. Each assignment starts with zero
   allowed calls. The operator can change the allowance up to the ceiling
   without resetting that day's usage.
2. On the **operator only**, point `SCHEMATIC_INVITE_POOL` to a regular
   file owned by the service user, mode `0600`, outside project, web and
   upload directories. Use a JSON array of 1 to 64 objects, each with
   `origin` (a guest's HTTPS editor origin, no trailing slash) and `token`
   (that guest's secret). Never put this file in source control. Restart
   the operator after changes. Keep each assigned origin tied to its
   original volume. Back up the entire operator data directory with the
   guest data and keep the pool configuration separately protected.
3. Keep the operator behind its normal passkey. Only its builder manages
   links. The operator editor sets a random, secure, HTTP-only browser
   cookie for 31 days so a retry can find the same reservation.
   For these dedicated hosts, use passkeys as the identity gate. Do not
   put a second login prompt in front of the join screen, the guest
   sign-in screen or `/api/guest/accept`. Keep previews behind the
   workspace's own access check. Allow the operator to reach each guest's
   `/api/guest/control`
   via authenticated HTTPS POST without redirects. Preserve Host, Origin,
   cookies and the operator's `strict-origin` referrer policy for browser
   handoff. Never log request bodies, authorization headers or cookies.
   Do not add a public route to any internal listener.
4. Verify capacity and try the same short-lived link in two independent
   browsers using disposable installs. Check separate projects, suspended
   access, and link revocation before admitting a group. For lost passkeys,
   follow [manual recovery](#builder-access) on the active guest with its
   guest environment intact. A shared link cannot replace a passkey.

## Hosted pilot

Run one installation per invited workspace. Anyone with editor access
controls that entire installation, including data and publishing. Loopback does not isolate users on the same host.
For mutually untrusted workspaces, use separate hosts or network namespaces
and put the gateway in reach of each installation's loopback listeners.

Allocate a separate unprivileged OS user, supervised process and private
persistent volume per workspace. Require the mount in the service manager
so a missing disk cannot start an empty workspace. Keep history, cache and
credentials separate too.

Set up six distinct HTTPS origins with certificates at an external gateway.
Substitute your own names for the reserved examples. Include the browser
port in each URL if not 443.

| Workspace | Private editor and API | Private preview | Production only |
|---|---|---|---|
| Orchard | `edit-a.example.test` → 8100 | `preview-a.example.test` → 8101 | `live-a.example.test` → 8102 |
| Harbor | `edit-b.example.test` → 8200 | `preview-b.example.test` → 8201 | `live-b.example.test` → 8202 |

Protect the entire editor and preview origins with external identity and
access controls specific to each workspace. Use host-only cookies. Allow
editor event streams. Preserve Host and paths. Forward a public origin
**only** to its production-only port, with no fallback. Review every live
route and API before allowing visitors. Keep access restricted for private
apps. Use [default path routing](#serving-customers) for these examples.

Run each command as its own service user, with the Go toolchain available:

```
SCHEMATIC_EDITOR_ORIGIN=https://edit-a.example.test \
schematic -hosted -project-name Orchard -data /srv/orchard/data \
  -addr 127.0.0.1:8100 -apps-addr 127.0.0.1:8101 -prod-addr 127.0.0.1:8102 \
  -apps-url https://preview-a.example.test -prod-url https://live-a.example.test
```

```
SCHEMATIC_EDITOR_ORIGIN=https://edit-b.example.test \
schematic -hosted -project-name Harbor -data /srv/harbor/data \
  -addr 127.0.0.1:8200 -apps-addr 127.0.0.1:8201 -prod-addr 127.0.0.1:8202 \
  -apps-url https://preview-b.example.test -prod-url https://live-b.example.test
```

With `-hosted` or `SCHEMATIC_HOSTED=true`, startup requires a project name,
an absolute non-root data path, three numeric loopback IP listeners with
distinct ports (1 to 65535), and three distinct HTTPS DNS names for editor, preview and live.
The fake model is forbidden. A fresh store creates one project. On restart
the store must contain exactly one matching name. Changing the flag never
renames a project. Without hosted mode an existing name wins. The server
locks the directory but cannot verify persistence, cross-workspace uniqueness,
DNS, gateway policy or routing. Check these before sending invites.

- Check `/api/health` and wait for `/api/ready` to return 200 on each
  private editor. Test that an uninvited
  browser cannot open either private origin and an invite to one workspace
  cannot open the other. Check the tab and header, publish a test app,
  verify live links and confirm editor and draft routes are absent on live.
  Follow [builder enrollment](#builder-access) for each workspace.
- Budget CPU, RAM, disk and process limits per workspace. Measure builds
  and concurrent requests before adding users. Monitor disk growth from
  data, history, snapshots and build caches.
- Drain traffic and stop the process before backup, reload or upgrade.
  Back up the entire volume securely, including the key. Test a restore
  into an isolated copy with outbound effects disabled. For recovery,
  restore the matching volume and binary while stopped. Restart with the
  same settings, confirm the name, readiness and live route, then resume
  traffic. Never overlap two processes on one volume. See [Backup](#backup)
  and [Upgrade](#upgrade).

## The data directory

The data directory (`/data` in the container) holds the persistent state of
the system. There are two exceptions. A `-history` set outside the data
directory moves the history there. The Go build cache that code nodes use
lives at `-go-cache` when that is set. The container sets it to `/gocache`
(`SCHEMATIC_GOCACHE`). That cache is disposable: it is prewarmed in the
image and rebuilt on demand, so it needs no volume or backup.

| Path | What it holds |
|---|---|
| `schematic.db` | The model: blocks, edges, operations, revisions, provenance, intent, notes, ink, generations, environment values, and secrets (encrypted) |
| `events.db` | The live-sync event log |
| `secret.key` | The key that encrypts secrets (mode 0600). Without it, stored secrets cannot be read |
| `schematic.lock` | The lock that a running server or a restore holds. It stays in place |
| `app/draft.sqlite`, `app/prod.sqlite` | App data, one SQLite file per environment |
| `app/snapshots/<env>/g<seq>/<env>.sqlite` | Pre-promote snapshots of app data, for manual recovery only |
| `auth/<env>/<users block>.sqlite` | Users and sessions of each `users` block, per environment |
| `capture/<env>.sqlite` | The capture inbox: email and requests that the draft did not send |
| `history/` | Git repository with one text snapshot commit per applied generation |
| `code/` | Built code nodes, the wazero cache, and the Go build cache when `-go-cache` is not set |
| `sites/`, `artifacts/`, `caddy/` | Active static sites, uploaded frontend zips (one read-only file per SHA-256, never deleted yet), Caddy storage |
| `builder-access/access.sqlite` | Local workspace marker or builder passkeys (public credentials) and hashed enrollment code |
| `openai-usage.json` | Workspace daily call counter |
| `feedback/<id>/` | Feedback bundles from the in-app Feedback button |

## Backup

Stop the server, copy the whole data directory, then start the server again.
A copy taken while the server runs can tear a SQLite file, because a raw
file copy can miss the WAL. A volume or filesystem snapshot that is atomic
over the whole directory is also fine.

- Keep `secret.key` with the copy, and keep the copy private. The model
  without the key loses its secrets. The key with the model exposes them.
- `history/` is read-only output. The server writes it and resets its
  worktree on start. Do not commit to it or edit it. Back it up with the
  rest: it is what `schematic restore` reads.
- If you set `-history` outside the data directory, copy that directory too.

## Upgrade

**Moving to passkeys (#42):** Keep the same data directory and workspace.
Existing projects, app data and history stay in place. Old local settings
(`llm.json` and `siwc/`) are no longer read. Treat old files and backups
as sensitive. Configure optional features in the server environment instead.
An IP-bound remote pilot must first move to [HTTPS with separate DNS
names](../deploy/coolify/pilot.md#upgrade-an-ip-bound-pilot). Remove the old
pilot credentials. After startup, [invite the builder](#builder-access)
if not already enrolled. Keep the editor hostname stable on later upgrades.

**Stop the old server before you start the new one.** Allow brief downtime.
Only one process can hold the data directory lock. A rolling or blue-green
deployment that starts the replacement first will fail, even with one
replica. Never delete `schematic.lock` or bypass the lock.

1. Prepare the new image or binary and keep the previous version for rollback.
2. Drain traffic, stop the old server and wait for it to exit. Take a
   [backup](#backup) while it is stopped.
3. Start one replacement with the same data directory and updated settings.
4. On the private editor port, check `GET /api/health` for the expected
   version. Wait for `GET /api/ready` to return **200** before routing
   traffic. Check a known prod route if you have one.

Use a stop-first rollout on every upgrade:

| Platform | Setting or action |
|---|---|
| Coolify | **Stop** the application, wait for it to stop, then **Deploy**. Do not rely on a rolling redeploy. |
| Docker Compose | Run `docker compose stop` before `docker compose up -d` with the new image. Keep the data volume. |
| Docker Swarm | Set `deploy.replicas: 1` and `order: stop-first` under both `deploy.update_config` and `deploy.rollback_config`. |
| Kubernetes Deployment | Set `spec.replicas: 1`, `spec.strategy.type: Recreate` and an HTTP readiness probe on `/api/ready` on the editor port. |
| Plain binary | Stop the service, replace the binary, then start the service. |

`/api/health` checks liveness, not prod startup. `/api/ready` returns **503**
while prod restores its current generation. After startup it returns **200**
if restore succeeded (including when there is no generation yet) or prod
published a generation. Otherwise it returns **503** until a publication
succeeds. A published generation can be **degraded** and still return **200**.
Check the Prod chip and server logs for skipped changes or restore errors.
If a Kubernetes Service stops routing to an unready pod, use a private
port-forward to the pod's editor port to inspect and recover it.

To roll back the server, stop the replacement and save its data separately.
Restore the complete pre-upgrade backup into a clean data directory and
start the previous version against it. This discards writes since the backup.
Verify the version and prod route again; older versions may lack `/api/ready`.

The draft and prod each stay pinned to the
stack version they last applied (oracle M5). After an upgrade, their plans
stay empty and nothing that runs changes. When the new binary has a newer
stack, the UI shows "Stack upgrade available" with a **Review** button. Each
upgrade has its own plan. "Upgrade the draft stack" is confirmed with
**Upgrade draft**. "Upgrade prod stack · generation N" is confirmed with
**Promote**. Prod moves to the new stack only through that promote.

## Restore (disaster recovery only)

`schematic restore` replaces the model with the text snapshot of one
generation. Use it when the model is lost or damaged, not as undo. To go
back to an earlier configuration, open the Prod chip and use **Roll back to
this generation**.

```
# Examples assume the default ./data directory. For a different directory
# set SCHEMATIC_DATA to that directory and adjust the history path.
# the history worktree, or a copy of it
schematic restore -from ./data/history
# a commit of <data>/history
schematic restore -from 3f2a9c1
# a commit of another history
schematic restore -from 3f2a9c1 -history DIR
```

- Stop the server first. Restore takes the data directory lock and refuses
  while a server holds it.
- The whole snapshot is checked first. Restore refuses any edited, missing,
  or extra file.
- App data and ink are not touched. Nodes that survive keep their notes.
- The draft applies the restored model on the next start. Prod changes only
  when you promote.

In the container, stop it, then run restore once on the same volume:

```
docker stop schematic
docker run --rm -v schematic-data:/data schematic restore -from /data/history
docker start schematic
```

## Prod email

The draft never delivers email. It lands in the capture inbox (decision
#17). Prod delivers email only through a mail server that you configure:

```
schematic -prod-smtp <mail-host>:587 -prod-smtp-user <login>
```

- The password is the prod credential that the email integration names.
  Set `credentials.apiKey` on the email integration block to a name, for
  example `SMTP_PASSWORD`. Then open **More → Environment**, choose **Prod**, and
  fill in the form: **Name** set to that name, Kind **Secret
  (write-only)**, and **Value** set to the password. Then choose **Save**.
- The connection uses STARTTLS when the server offers it. The mail server
  must have a public address, because prod egress refuses private and
  loopback addresses.
- Without `-prod-smtp`, prod email fails. It is never captured.

## Network exposure

Configured commands without explicit auth can bind wildcard listeners.
Use passkeys. Bind both ports to loopback
or publish container ports on loopback only. Protect all remote paths with
HTTPS. Set `SCHEMATIC_EDITOR_ORIGIN`, `SCHEMATIC_PREVIEW_ORIGIN` and
`SCHEMATIC_LIVE_ORIGIN` to the exact browser origins on separate DNS names,
not IPs or different ports on one name. Include any nonstandard HTTPS port.
Preserve Host and paths. These settings do not provide DNS or TLS.

### Serving customers

For a reverse proxy on the same host, start the binary with:

```
SCHEMATIC_EDITOR_ORIGIN=https://edit.example.test \
SCHEMATIC_PREVIEW_ORIGIN=https://preview.example.test \
./schematic -addr 127.0.0.1:8080 -apps-addr 127.0.0.1:8081 \
  -prod-addr 127.0.0.1:8082 -prod-url https://shop.example.test
```

Terminate HTTPS at the proxy and forward **only** the customer origin to
port 8082. Preserve the request path and Host. With default path routing,
use HTTP to that loopback port. Before the first promotion it returns 404.
After promotion it serves prod routes such as `/prod/<block>/`, including
their APIs. Review access controls on all promoted routes before exposing
the listener. Never forward customer traffic to ports 8080 or 8081.

Route the private editor to 8080 and private preview to 8081. The builder
passkey does not protect published pages. Enforce any visitor restrictions
separately. Do not forward a public hostname to the combined apps listener.
