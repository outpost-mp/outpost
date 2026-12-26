---
title: Typed commands no longer run an old program after web updates
status: Built (this PR); tried on Linux, untested on macOS, Windows and the real cluster
size: M
release: 1.6
manual: Unit tests, and a hand run on Linux with the published 1.6.0 as the old program; macOS and Windows need a real machine
---
Updates from the web UI go to `<data>/agent` and leave the installed program alone, so `outpost repin --controller` failed
with "flag provided but not defined" on nodes installed before 1.5.17. Replacing `/usr/local/bin/outpost` is not an option
on Linux: the node has an account of its own and the controller is confined, and neither may become able to change a
program that root runs (admin commands run only from there, the owner's decision of 2026-12-25). So:

- **Without sudo** the installed program passes the command on to the newest copy of the node (`typed_command.go`), if that
  file and every folder above it belong to root or the person typing and nobody else can write them. Whoever could change
  that copy already has that person's rights. Never as root, never from the controller's folder, never a version on trial.
- **With sudo** the installed program runs, says that it is old, and prints the command that updates it.
- **A node that runs as root** (every Mac) replaces the installed program itself after the controller has accepted the new
  version (`installed_refresh_unix.go`). It could always write that file, so it gains nothing. Not on a Linux machine with
  a controller, whose service starts from the same file and would skip its trial.
- **Windows**: `outpost.exe` passes typed commands on. The launcher generation goes to 2, so service nodes replace their
  `outpost.exe` once more. A `--no-service` node needs the install command again.
- **Older installed programs** can do none of this. The node reports one (`old_program` in the heartbeat; recognised by the
  missing text `OUTPOST_TYPED|`), and the Nodes page shows the command to paste once. No notice after later updates.

Not changed: signature checks, the trial of a new version, rollback. After a rollback the installed program can be newer
than what runs; it starts the pinned version as before.

**Limits.** A Linux folder that is writable for the group anywhere on the path (some systems' home folders) counts as
changeable by others: the installed program then runs and says that it is old. The printed command assumes the public
releases; the web UI knows about another update repository, the command line does not.
