---
title: Web updates replace the installed outpost.exe on Windows when needed
status: Built (this PR); not yet run on real Windows
size: M
release: 1.0
manual: Unit tests cut the replacement off at every step and fail each call; the Windows calls themselves need the lab's Windows VM (update, reboot and install stages of .gitea/workflows/lab-windows.yml)
---
(2026-12-24, found in lab run 408: the Windows VM ran 1.5.16 with an `outpost.exe` from 1.5.3.) Web-UI updates put the new version into `node\agent`; the installed `outpost.exe` (the service's launcher, the tray, `uninstall node`) stayed at the first installed version for good. Two changes:

- **The tray switches to the version the node runs**, as on Linux and macOS (`tray_newest_windows.go`), also after a rollback.
- **A service node replaces `outpost.exe` when its launcher generation is older** than the running version's (`launcherInfo` in `launcher_refresh.go`), after the controller has accepted the new version, so never with one that fails its trial. It is not replaced at every update on purpose: the launcher is what falls back to an older version when a new one does not start.

Safety: Windows can rename but not overwrite a running program, so the swap takes two renames. The service is first pointed at the checked new file under its other name, so at every moment the program it is set to start exists and is whole; a swap that was cut off is finished at the next connection. A failure leaves the old program in place. The files and the service's setting are flushed to disk at each step, and the second name goes at a later start. Rolling the node back to an older version works as before, because the launcher follows the pin whatever its own version is.

Two separate reviews found eleven problems, fixed before merge. The serious one was that a per-user tray running from `agent\` started the node without its launcher, so it could not be rolled back. The tray now always starts the installed `outpost.exe`, and does not switch to a version from before this change (after a rollback) or to a program another account owns.

Not covered: per-user (`--no-service`) nodes, which have no service setting to cover a cut-off swap; run the install command again there. A new launcher that itself fails to start would need a person: its first start is the next restart of Windows or the service, and the replaced file is kept as `outpost.old-*.exe` until then.
