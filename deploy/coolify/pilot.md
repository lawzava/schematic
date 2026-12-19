# Private pilot: one Compose project, one workspace per invite

Use this only for trusted testers on loopback or a restricted tailnet.
For remote use, set `PILOT_DOMAIN` to a private DNS suffix you control.
Configure trusted HTTPS for landing and each slot's `SLUG`, `preview-SLUG`
and `live-SLUG` names under that suffix. Route each name to its own
upstream below. Preserve Host, Origin, paths and streaming. Reject unknown
hosts. Only the TLS gateway should reach the raw HTTP ports. Restrict
access by device and slot. Never expose this pilot publicly.

The landing page accepts waitlist entries only. **No signup provisions a
workspace or sends an invitation.** Each explicit slot gets one nonroot
container, its own named `/data` volume, bridge network and builder passkeys.
Containers still share a host and kernel. Separate bridges do not block
outbound traffic or access through published ports. Browsers share cookies
across ports. Trust every builder, service and live app on that address.
Separate ports are not a cookie security boundary. Do not use this for
hostile tenants or sensitive data. The HTTP form writes real waitlist
records. Use synthetic addresses for private tests only. Collect real
signups only on a separate TLS-protected landing deployment.

## Prepare offline

Use a private operator account and trusted parent directory outside the
checkout. Keep the output off shared storage and out of build contexts.
Stage the same approved image on the target first, with a unique, immutable
local tag per release. The generated stack never builds or pulls it.
Set `PILOT_IP` to a numeric loopback address for local use or the target's
verified Tailscale IPv4 address. Reserve a free contiguous port range.

```sh
umask 077
PILOT_DIR="$HOME/private-pilot"
go run ./tools/pilot -host "$PILOT_IP" -domain "$PILOT_DOMAIN" -base 9100 \
  -image schematic:pilot-r1 -out "$PILOT_DIR" -slot oak -slot ash
STACK="$PILOT_DIR/compose-2-pilot-r1.yaml"
docker compose -f "$STACK" config --quiet
```

Use opaque slugs, never names, email addresses or account IDs. Start with
a lowercase letter, then up to 23 lowercase letters or digits. Keep a
separate private roster. The base port serves landing. Slots get three
consecutive ports in order:

| Service | Editor and MCP | Preview | Live |
|---|---:|---:|---:|
| slot-oak | 9101 | 9102 | 9103 |
| slot-ash | 9104 | 9105 | 9106 |

For loopback only, omit `-domain` to use the generated `.localhost` URLs.
Editor and preview require builder access. Restrict live separately.
Landing has no login either. Budget one CPU and 1 GiB per workspace,
plus landing, Docker and host overhead. Monitor disk and build memory.

The generator is silent on success. Back up the entire `0700` directory
encrypted. Its `0600` files include immutable `compose-COUNT-TAG.yaml`
snapshots and one `invite-SLUG.json` routing receipt per slot.
After retirement use `compose-COUNT+retiredN-TAG.yaml`. COUNT includes
retired slots and N counts `retired-N` records. Keep all records and receipts.
The receipt lists `Editor`, `Preview` and `Live`. It grants no access.
The tool sends nothing.

## Upgrade an IP-bound pilot

Block old routes, stop all writers and back up the roster, operator
directory, image and full volumes. Keep the old directory offline. Old
receipts are incompatible. Generate into a **new** private directory
using the same ordered slot list, host and base, plus `-domain`. Replay
each retirement in order before applying anything. Verify the final
snapshot excludes retired slots. Keep the original Compose project name,
service names and exact volume mappings. Stop if a volume would change.

Remove legacy gateway credentials and configure the HTTPS routes above.
Deploy only the final snapshot. Existing workspaces stay on their original
volumes. Old model settings are not read. Enroll each builder below.

## Start and onboard

Create one new Coolify **raw Docker Compose** service on the prepared host.
Use only the YAML snapshot. Keep the same project identity for its lifetime.
Disable automatic deploys, proxy integration and shared/predefined networks.
Do not inject shared credentials or mount the Docker socket. For local
Compose use a dedicated, stable project name with `-p` on every command.
Never operate the same stack through both managers.

Before granting access, verify actual host bindings, distinct networks and
volume mounts, and no added proxy routes. Stop if the manager overrides
them. Check container health and `/api/ready`. Confirm private editor data
and previews reject anonymous requests and another slot's session,
and that live serves no editor or draft. Check the workspace name, publish
a test app, and verify persistence after a stop and start.

Verify the builder's identity and slot. Set `SLOT_ID` to that running
container's ID on the Docker host. Issue the first code privately:

```sh
docker exec "$SLOT_ID" /schematic invite -data /data
```

Give the builder the exact `Editor` URL and one-time code privately.
Follow [enrollment](../../docs/install.md#builder-access). If all passkeys
are lost, first verify identity out of band and confirm the slot again.
Only then revoke all old builder access and deliver the new code:

```sh
docker exec "$SLOT_ID" /schematic recover -data /data -confirm-identity
```

The generated stack needs no secrets for manual editing. For optional
[OpenAI prompts or MCP](../../docs/install.md#optional-prompts-and-agents),
inject operator settings per service outside generated files. Never
share tokens across slots. Feedback stays in each workspace's volume.

## Operate, export and recover

- **Before each change:** make a fresh encrypted backup of the complete
  private directory. Verify it against the roster. Use one writer only.
  On a write error the generator tries to remove only files it just created.
  Keep revoked ports blocked and slots stopped. Retry a failed retirement
  before any other change. If interrupted or cleanup fails, restore the
  backup into a new private directory offline. Replay any pending retirement
  there before using any snapshot. Verify every retired slot is absent.
  Never deploy the backup itself or regenerate credentials for existing data.
- **Add or upgrade:** repeat the full ordered list, same host, domain, base and
  directory. Append new slots only. For an upgrade change the image tag.
  An identical run keeps the existing files. Never edit snapshots, delete
  receipts, rename slots or recycle ports. Stop if state fails validation.
- **Stop first:** before applying a replacement snapshot, stop the old
  stack and verify every writer has exited. Back up every complete volume
  separately, including hidden files, SQLite sidecars, history and
  `secret.key`. Keep the old image, slot mapping and matching operator
  directory. Apply the new YAML in place, not as a rolling deployment.
  Repeat the access and persistence checks.
- **Export:** the operator can export landing entries as private JSON
  using the command below on the Docker host. Set `LANDING_ID` to the
  verified running landing container and `EXPORT` to a new private file
  outside the generator directory. Treat entries as untrusted personal
  data. For a workspace export, take only its stopped full-volume backup.
  It contains secrets, not a sanitized report.

  ```sh
  (umask 077; set -C; docker exec "$LANDING_ID" /schematic waitlist > "$EXPORT")
  ```

- **Restore:** stop all affected writers. Restore each complete backup to
  its own empty volume with original permissions and ownership (UID/GID
  65532). Verify the mounts and roster, restore matching configuration and
  image, then start and recheck. An image rollback does not undo data
  changes. Test recovery privately before relying on backups.
- **Revoke:** deny the device and all three ports first. Stop the slot,
  remove its container without removing its volume, and record the
  retirement on the private roster. Rerun the same generator command with
  the full ordered list and `-retire oak` (substitute the actual slug).
  Retire one existing slot per run. Do not add slots even on a retirement retry.
  Apply the new snapshot and verify no orphan container or route remains.
  Generation alone does not stop any service. Keep retired slugs in every
  future `-slot` list. Their ports stay reserved; their services stay out.
  **Never roll back to a snapshot or operator directory predating a
  retirement.** Check the roster and generate a current snapshot with
  the required image tag. Revoke any separate agent token. Use a fresh
  slot for a new builder, not another builder's volume.
- **Retention:** retirement does not delete data. Preserve volumes,
  backups and operator records. Never use a volume-removing teardown.
  A future wipe is a separate manual operation, never automatic. Verify
  the retired slot, project and exact volume against the roster and old
  mount records. Confirm no container uses it. Obtain explicit owner
  confirmation for that exact volume before removing it individually.
  Record the result. Keep backups and retirement records intact.
