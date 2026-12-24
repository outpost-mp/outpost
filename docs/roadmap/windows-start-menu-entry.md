---
title: Windows Start menu entry for the tray icon
status: Built (this PR); not yet run on real Windows
size: S
release: 1.0
manual: Unit tests cover the entry's command and quoting; writing the shortcut needs Windows (checked by testing/windows/check-windows.ps1 in the lab's Windows stages)
---
(2026-12-24, owner asked how to get the tray icon back without signing in again.) After **Close this icon only** or **Quit Outpost** the only ways back were a new sign-in or a long command. The installer now adds **Outpost** to the Start menu: for every account with the service, for the person who installs with `--no-service`. It runs the tray as whoever clicked it, and if the service is stopped it starts it, which the sign-in entry does not do. A second click while the icon is there does nothing. A service node installed earlier adds the entry once after an update (marker `.start-menu-v1`, so an entry somebody deletes stays deleted), and `uninstall node` removes it. Code: `cmd/outpost/start_menu.go`, `start_menu_windows.go`, `runTray` in `tray.go`.

Not chosen: having the service start the icon in signed-in people's sessions, or a second service. Restarting a service needs admin tools, it would undo "Close this icon only", and a SYSTEM service starting programs on desktops looks suspicious to antivirus programs.

Known limit: web-UI updates do not replace the installed `outpost.exe`, which is what runs the tray. On a node installed before this, the entry shows the icon but does not start a stopped node until the install command is run again.
