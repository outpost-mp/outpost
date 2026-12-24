---
title: Web updates replace the installed outpost.exe on Windows when needed
status: Built (#894); works on the lab's Windows Server 2022 VM
size: M
release: 1.0
manual: Unit tests cut the replacement off at every step and fail each call; the Windows calls themselves need the lab's Windows VM (update, reboot and install stages of .gitea/workflows/lab-windows.yml)
---
(2026-12-24, found in lab run 408: the Windows VM ran 1.5.16 with an `outpost.exe` from 1.5.3.) Web-UI updates put the new version into `node\agent`; the installed `outpost.exe` (the service's launcher, the tray, `uninstall node`) stayed at the first installed version for good. Two changes:

- **The tray switches to the version the node runs**, as on Linux and macOS (`tray_newest_windows.go`), also after a rollback.
- **A service node replaces `outpost.exe` when its launcher generation is older** than the running version's (`launcherInfo` in `launcher_refresh.go`), after the controller has accepted the new version, so never with one that fails its trial. It is not replaced at every update on purpose: the launcher is what falls back to an older version when a new one does not start.

Safety: Windows can rename but not overwrite a running program, so the swap takes two renames. The service is first pointed at the checked new file under its other name, so at every moment the program it is set to start exists and is whole; a swap that was cut off is finished at the next connection. A failure leaves the old program in place. The files and the service's setting are flushed to disk at each step, and `outpost.new.exe` goes at a later start. Rolling the node back to an older version works as before, because the launcher follows the pin whatever its own version is.

Two separate reviews found eleven problems, fixed before merge. The serious one was that a per-user tray running from `agent\` started the node without its launcher, so it could not be rolled back. The tray now always starts the installed `outpost.exe`, and does not switch to a version from before this change (after a rollback) or to a program another account owns.

Not covered: per-user (`--no-service`) nodes, which have no service setting to cover a cut-off swap; run the install command again there. A new launcher that itself fails to start would need a person: its first start is the next restart of Windows or the service, and the replaced file is kept as `outpost.old-*.exe` until then.

**Lab result, 2026-12-24 (Windows Server 2022 VM, 1.5.16-dev.436 to dev.443, runs 432 to 437):** after the update the node replaced its 1.5.3 `outpost.exe` with dev.443 and the service pointed at it again; the node came back by itself after Windows restarted; rolling back and updating passed both before and after the replacement. The one-paste and the per-user install passed on the VM (34 and 20 PASS, 0 FAIL).

Found there and fixed in #906:

- `outpost.new.exe` stayed after the restart. It was a second name (hard link) of the running `outpost.exe`, and Windows most likely removes no name of a running program. `outpost.exe` is now a copy of its own, so the other file can go. A node that already took dev.443 keeps the harmless second name until its next replacement or install.
- The install stage expected the newest release the controller holds, but Add node installs the controller's own version; the update stage took two dev builds of the same version for equal and skipped its first update; the node check warned that the newest agent was not running when `outpost.exe` itself ran the node.

**Second lab run, 2026-12-24 (1.5.16-dev.452, runs 446 to 450):** all stages green. With a 1.5.15 `outpost.exe` put back first, the node replaced it with dev.452, and after Windows restarted no other `outpost*.exe` was left. The install stage passed whole (34 and 20 PASS, 0 FAIL), and uninstall removed the Start menu entry.

Still untested on real Windows: a power cut during the replacement, the tray switching version, clicking the Start menu entry, Windows 10 and 11.
