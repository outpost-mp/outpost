---
title: Admin commands run only the installed program
status: Built (this PR); untested on the real cluster and on macOS
size: S
release: 1.5
e2e: modelshare.py, wizard.py
---
`sudo outpost share ...` is root outside the service's confinement, but it passed itself on to the newest copy in the
controller's data folder, and the web UI gave the command with that copy's path. The confined service can write that
folder, so a service that was broken into could wait for the next `sudo outpost share` and become root on the machine.
The owner chose the simpler of two ways out (2026-12-25): admin commands stay in `/usr/local/bin/outpost`, which only
root can replace. The other way, checking the copy's signature first, would not work for branch builds, which are unsigned.

- `cliSwitchToNewest` is removed. `exe` in `GET /api/model-shares` is always `/usr/local/bin/outpost`.
- Updates from the web UI cannot replace that program (the service may not write there, on purpose), so it can be older
  than the controller. `adminExeUpdate` (`admin_exe.go`) reads its version, and when it is older or missing the answer
  carries `exe_update`: Settings and the setup wizard then show a command to paste first. It downloads the release
  file of the controller's own version, checks it against `SHA256SUMS` and installs it, without a restart.
- With another update repository or server the page gives only the install step, for a file the person fetches.

**Limits.** An installed program from an earlier release still passes `share` on by itself until it is updated, which is
why the first command is shown for every older version and not only for those that do not know `share`. The check is
against `SHA256SUMS` from the same release, like the install command in the docs, not against the signature. A
controller that was broken into can still show a false command on the page: read what you paste with `sudo`. After a
restart the service starts from the installed program directly while no newer copy exists; that is what a fresh install does.
