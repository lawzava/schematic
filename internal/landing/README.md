# Invitation waitlist

Start the standalone site with an empty, private directory. Use a persistent
volume for real submissions. The directory must be writable by the server.

```console
schematic landing -data ./invitations
```

`-addr` defaults to `SCHEMATIC_ADDR`, otherwise IPv4 loopback on port 8080.
Both commands take `-data` from `SCHEMATIC_DATA`, otherwise `./data`.
The form stores submissions in every deployment. Use only synthetic
addresses on loopback. For real invitations, deploy landing
separately behind TLS and restrict direct access to the listener.

1. Run the container's `healthcheck` with the same `SCHEMATIC_ADDR`.
2. Visit `/`, submit a test address, and check the confirmation at `/joined`.
   Repeat with different capitalization. Restart with the same directory.
3. On a private terminal, run:

```console
schematic waitlist -data ./invitations
```

Expect one JSON array entry with `email` and the original UTC `joined_at`.
The command reads `waitlist.sqlite` without starting a server. Anyone with
read access to the file can see the list. Keep the output out of logs.
Follow up manually. No email, account or app is created on submission.
Verify the builder's identity and issue a one-time code from the target
workspace, not this directory. See [first enrollment](../../docs/install.md#builder-access).

The site shares a burst of 30 submissions across visitors and restores one
slot per second. It does not store visitor IPs. Add per-client limits at the
proxy if needed.
